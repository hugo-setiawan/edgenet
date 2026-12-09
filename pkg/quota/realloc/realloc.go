/*
Copyright 2026 Contributors to the EdgeNet project.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package realloc computes how unused quota is lent from namespaces whose
// estimated demand is below their assigned quota to namespaces whose demand
// is above it. It is a pure function over integers: it has no Kubernetes
// types, no clock and no randomness, so the same input always gives the same
// output.
//
// Symbols follow the paper: q is the assigned quota, D is the (estimated)
// demand, and delta is the signed adjustment, so that the effective quota is
// q + delta. A negative delta means the namespace lends, a positive delta
// means it borrows. One call handles one resource type; the caller runs it
// once per resource and chooses the unit (for example millicores for CPU and
// bytes for memory).
package realloc

import (
	"fmt"
	"math/bits"
	"sort"
)

// Namespace is the input for one namespace and one resource type.
type Namespace struct {
	// Name identifies the namespace. Names must be unique; they are also
	// used to break ties so that the output does not depend on input order.
	Name string
	// Tenant is the tenant that owns the namespace.
	Tenant string
	// Assigned is q(v), the quota set by the administrator. Must be >= 0.
	Assigned int64
	// Demand is the estimated demand of the namespace. Must be >= 0.
	Demand int64
	// Adjustment is the delta(v) currently applied to the namespace.
	Adjustment int64
}

// Options configures one round.
type Options struct {
	// HeadroomPermille is the part of q(v), in thousandths, that a lender
	// keeps on top of its demand and does not lend (h in the plan). 0 lends
	// all of q(v) - D(v). Must be in [0, 1000].
	HeadroomPermille int64
	// TenantFirst matches lenders and borrowers inside each tenant before
	// any quota crosses a tenant boundary.
	TenantFirst bool
	// CrossTenant allows quota to be lent between tenants.
	CrossTenant bool
	// Granularity g is the smallest step in which quota is lent or
	// borrowed. Surplus is rounded down to it and every grant is a multiple
	// of it. Must be >= 1.
	Granularity int64
	// MinStep suppresses small changes: if no namespace's target differs
	// from its current adjustment by at least MinStep, the round keeps the
	// current adjustments. Changes needed to restore conservation or the
	// guarantee are never suppressed.
	MinStep int64
}

// Result is the outcome of one round.
type Result struct {
	// Target is the adjustment delta*(v) per namespace name. It sums to 0.
	// When Changed is false it equals the current adjustments.
	Target map[string]int64
	// Changed reports whether Target differs from the current adjustments.
	Changed bool
	// TotalSurplus and TotalNeed are the sums of s(v) and n(v) before
	// matching, and Matched is the total amount lent in this round.
	TotalSurplus, TotalNeed, Matched int64
}

// Solve computes the target adjustments for one resource type.
func Solve(namespaces []Namespace, opt Options) (Result, error) {
	if err := validate(namespaces, opt); err != nil {
		return Result{}, err
	}

	// Work on a copy sorted by name, so that every loop below visits the
	// namespaces in the same order whatever the input order.
	ns := make([]Namespace, len(namespaces))
	copy(ns, namespaces)
	sort.Slice(ns, func(i, j int) bool { return ns[i].Name < ns[j].Name })

	g := opt.Granularity
	surplus := make([]int64, len(ns))
	need := make([]int64, len(ns))
	borrowed := make([]int64, len(ns))
	lent := make([]int64, len(ns))

	var res Result
	for i, v := range ns {
		headroom := mulDivCeil(v.Assigned, opt.HeadroomPermille, 1000)
		if s := v.Assigned - v.Demand - headroom; s > 0 {
			surplus[i] = floorTo(s, g)
		}
		if n := v.Demand - v.Assigned; n > 0 {
			need[i] = n
		}
		res.TotalSurplus += surplus[i]
		res.TotalNeed += need[i]
	}

	if opt.TenantFirst {
		for _, group := range groupByTenant(ns) {
			res.Matched += match(group, ns, surplus, need, borrowed, lent, g)
		}
	}
	if opt.CrossTenant {
		all := make([]int, len(ns))
		for i := range all {
			all[i] = i
		}
		res.Matched += match(all, ns, surplus, need, borrowed, lent, g)
	}

	target := make(map[string]int64, len(ns))
	for i, v := range ns {
		target[v.Name] = borrowed[i] - lent[i]
	}
	res.Target, res.Changed = stabilize(ns, target, opt)
	return res, nil
}

// stabilize applies the stability rule to a computed target map. The target
// is kept only if some namespace's target differs from its current
// adjustment by at least opt.MinStep, unless the current adjustments violate
// conservation or the guarantee, in which case the target is applied
// regardless. When the target is not applied, the current adjustments are
// returned instead. ns must be in name order.
func stabilize(ns []Namespace, target map[string]int64, opt Options) (map[string]int64, bool) {
	var maxDiff, currentSum int64
	guaranteeBroken := false
	for _, v := range ns {
		if d := abs(target[v.Name] - v.Adjustment); d > maxDiff {
			maxDiff = d
		}
		currentSum += v.Adjustment
		if v.Assigned+v.Adjustment < min64(v.Assigned, v.Demand) {
			guaranteeBroken = true
		}
	}

	changed := true
	switch {
	case maxDiff == 0:
		changed = false
	case currentSum != 0 || guaranteeBroken:
		changed = true
	default:
		changed = maxDiff >= opt.MinStep
	}
	if !changed {
		current := make(map[string]int64, len(ns))
		for _, v := range ns {
			current[v.Name] = v.Adjustment
		}
		return current, false
	}
	return target, true
}

// match lends surplus to need among the namespaces at the given indices, and
// returns the total amount lent. It updates surplus, need, borrowed and lent
// in place. idx must be in name order.
func match(idx []int, ns []Namespace, surplus, need, borrowed, lent []int64, g int64) int64 {
	var totalS, totalN int64
	for _, i := range idx {
		totalS += surplus[i]
		totalN += need[i]
	}
	if totalS == 0 || totalN == 0 {
		return 0
	}
	x := min64(totalS, totalN)
	return matchAmount(idx, ns, surplus, need, borrowed, lent, x, totalS, totalN, g)
}

// matchAmount lends the amount x from the surplus of the lenders in idx to
// the need of the borrowers in idx, and returns the amount lent. It updates
// surplus, need, borrowed and lent in place. idx must be in name order. The
// lenders give in proportion to their surplus, exactly as in Solve; only the
// borrower split differs between the two algorithms.
func matchAmount(idx []int, ns []Namespace, surplus, need, borrowed, lent []int64, x, totalS, totalN, g int64) int64 {
	// Borrowers get a share of x in proportion to their need, rounded down
	// to the granularity.
	var granted int64
	for _, i := range idx {
		if need[i] == 0 {
			continue
		}
		b := floorTo(mulDiv(x, need[i], totalN), g)
		borrowed[i] += b
		need[i] -= b
		granted += b
	}
	if granted == 0 {
		return 0
	}

	// Lenders give exactly the granted amount, in proportion to their
	// surplus. Surplus and granted are multiples of g, so the rounding
	// remainder is too, and it always fits into the lenders' unused surplus.
	take := make(map[int]int64, len(idx))
	var taken int64
	var lenders []int
	for _, i := range idx {
		if surplus[i] == 0 {
			continue
		}
		lenders = append(lenders, i)
		t := floorTo(mulDiv(granted, surplus[i], totalS), g)
		take[i] = t
		taken += t
	}
	rem := granted - taken
	if rem > 0 {
		// Largest remaining surplus first; ties by name (lenders is
		// already in name order and the sort is stable).
		sort.SliceStable(lenders, func(a, b int) bool {
			return surplus[lenders[a]]-take[lenders[a]] > surplus[lenders[b]]-take[lenders[b]]
		})
		for _, i := range lenders {
			if rem == 0 {
				break
			}
			extra := min64(rem, surplus[i]-take[i])
			take[i] += extra
			rem -= extra
		}
	}
	for i, t := range take {
		surplus[i] -= t
		lent[i] += t
	}
	return granted
}

// groupByTenant returns the indices of ns grouped by tenant. Groups are in
// tenant-name order and indices inside a group keep the name order of ns.
func groupByTenant(ns []Namespace) [][]int {
	byTenant := map[string][]int{}
	var tenants []string
	for i, v := range ns {
		if _, ok := byTenant[v.Tenant]; !ok {
			tenants = append(tenants, v.Tenant)
		}
		byTenant[v.Tenant] = append(byTenant[v.Tenant], i)
	}
	sort.Strings(tenants)
	groups := make([][]int, 0, len(tenants))
	for _, t := range tenants {
		groups = append(groups, byTenant[t])
	}
	return groups
}

func validate(ns []Namespace, opt Options) error {
	if opt.Granularity < 1 {
		return fmt.Errorf("granularity must be >= 1, got %d", opt.Granularity)
	}
	if opt.HeadroomPermille < 0 || opt.HeadroomPermille > 1000 {
		return fmt.Errorf("headroom must be in [0, 1000] permille, got %d", opt.HeadroomPermille)
	}
	if opt.MinStep < 0 {
		return fmt.Errorf("min step must be >= 0, got %d", opt.MinStep)
	}
	seen := make(map[string]bool, len(ns))
	for _, v := range ns {
		if seen[v.Name] {
			return fmt.Errorf("duplicate namespace %q", v.Name)
		}
		seen[v.Name] = true
		if v.Assigned < 0 || v.Demand < 0 {
			return fmt.Errorf("namespace %q: assigned and demand must be >= 0", v.Name)
		}
	}
	return nil
}

// mulDiv returns floor(a*b/c) for a, b >= 0, c > 0, using a 128-bit
// intermediate product. The result must fit in an int64; every caller has
// b <= c, so the result is at most a.
func mulDiv(a, b, c int64) int64 {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	q, _ := bits.Div64(hi, lo, uint64(c))
	return int64(q)
}

// mulDivCeil returns ceil(a*b/c) under the same conditions as mulDiv.
func mulDivCeil(a, b, c int64) int64 {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	q, r := bits.Div64(hi, lo, uint64(c))
	if r != 0 {
		q++
	}
	return int64(q)
}

func floorTo(x, g int64) int64 { return x - x%g }

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
