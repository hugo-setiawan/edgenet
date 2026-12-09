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

package realloc

import "sort"

// SolveWeighted implements the runtime quota computation of Koordinator's
// multi-hierarchy elastic quota management, restricted to a flat set of
// namespaces, as a comparison algorithm for Solve. The mapping is: the
// assigned quota q(v) is the group's "min" (the guarantee), the estimated
// demand D(v) is its "request", the effective quota is its "runtime", and
// the group's "shared-weight" defaults to q(v), which follows Koordinator's
// own default of the group's "max" in a setting without a per-namespace
// max.
//
// One global pass, with no tenant phase, faithful to Koordinator. The
// namespaces whose demand is at or below q(v) are lenders: they keep their
// demand plus headroom as runtime, and their unused q(v) forms the lendable
// pool. The namespaces whose demand exceeds q(v) ("borrowers") share the
// pool in proportion to their weights. A borrower that would be filled
// beyond its demand is capped, and the leftover stays in the pool for the
// next pass over the borrowers that are still short, whose total weight is
// smaller. The passes repeat until the pool is empty or no borrower is
// short.
//
// This is the worked example of the Koordinator design document, in which a
// borrower with a small request shares what it received but does not need
// with the borrowers that are still short.
//
// The lender side is shared with Solve: each lender gives in proportion to
// its surplus, so the two algorithms differ only in how the granted amount
// is split among the borrowers, and in that there is no tenant phase. The
// stability rule of Solve applies unchanged through stabilize.
func SolveWeighted(namespaces []Namespace, opt Options) (Result, error) {
	if err := validate(namespaces, opt); err != nil {
		return Result{}, err
	}

	// Work on a copy sorted by name, as in Solve, so that every loop visits
	// the namespaces in the same order whatever the input order.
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

	all := make([]int, len(ns))
	for i := range all {
		all[i] = i
	}
	totalS, totalN := res.TotalSurplus, res.TotalNeed
	if totalS > 0 && totalN > 0 {
		x := min64(totalS, totalN)

		// Koordinator's split: each borrower gets a share of the pool in
		// proportion to its weight q(v), not its need. A borrower that would
		// be filled beyond its demand is capped, and the leftover stays in
		// the pool for a further pass over the borrowers that are still
		// short, whose total weight is smaller. This is the iterative step
		// of the worked example in the Koordinator design document. Every
		// pass fills at least one borrower or grants at least g, so it
		// terminates.
		granted := shareByWeight(all, ns, need, borrowed, x, g)

		// The lenders give exactly the granted total, in proportion to
		// their surplus, which is the same rule as in Solve. granted is a
		// multiple of g and never above totalS.
		res.Matched = takeFromLenders(all, ns, surplus, lent, granted, g)
	}

	target := make(map[string]int64, len(ns))
	for i, v := range ns {
		target[v.Name] = borrowed[i] - lent[i]
	}
	res.Target, res.Changed = stabilize(ns, target, opt)
	return res, nil
}

// shareByWeight grants the pool x to the borrowers (need > 0) in idx, in
// proportion to their weight q(v), capped at the need. Within one pass,
// every share is computed from the same pool value, as in the worked
// example of the Koordinator design document. A borrower that is capped at
// its need, or whose share rounds below the granularity, leaves the
// sharing, and the leftover is shared again among the rest in the next
// pass, whose total weight is smaller. Returns the total granted, a
// multiple of g, at most x. The need and borrowed slices are updated in
// place.
func shareByWeight(idx []int, ns []Namespace, need, borrowed []int64, x, g int64) int64 {
	pool := floorTo(x, g)
	inPool := make(map[int]bool, len(idx))
	var totalW int64
	for _, i := range idx {
		if need[i] > 0 {
			inPool[i] = true
			totalW += ns[i].Assigned
		}
	}
	var granted int64
	for pool >= g && totalW > 0 {
		pass := int64(0)
		for _, i := range idx {
			if !inPool[i] {
				continue
			}
			w := ns[i].Assigned
			if w == 0 {
				// A borrower with no assigned quota has no weight and can
				// never receive a share, as a zero-weight group in
				// Koordinator. Its need stays unmet.
				delete(inPool, i)
				continue
			}
			share := floorTo(mulDiv(pool, w, totalW), g)
			if share > need[i] {
				share = need[i]
			}
			share = floorTo(share, g)
			if share == 0 {
				// The share rounds below one step. A borrower that cannot
				// take a full step at all leaves the sharing; the others
				// wait for a pass in which the smaller total weight gives
				// them a share.
				if need[i] < g {
					delete(inPool, i)
					totalW -= w
				}
				continue
			}
			if share > pool-pass {
				share = pool - pass
			}
			borrowed[i] += share
			need[i] -= share
			granted += share
			pass += share
			if need[i] <= 0 {
				delete(inPool, i)
				totalW -= w
			}
		}
		if pass == 0 {
			break
		}
		pool -= pass
	}
	return granted
}

// takeFromLenders takes the amount granted from the surplus of the lenders
// in idx, in proportion to their surplus, with the remainder taken by the
// lenders with the largest remaining surplus. It is the lender side of
// match in realloc.go, with the granted amount given instead of derived
// from the need. Updates surplus and lent in place. Returns granted.
func takeFromLenders(idx []int, ns []Namespace, surplus, lent []int64, granted, g int64) int64 {
	if granted == 0 {
		return 0
	}
	var totalS int64
	var lenders []int
	for _, i := range idx {
		if surplus[i] > 0 {
			lenders = append(lenders, i)
			totalS += surplus[i]
		}
	}
	take := make(map[int]int64, len(lenders))
	var taken int64
	for _, i := range lenders {
		t := floorTo(mulDiv(granted, surplus[i], totalS), g)
		take[i] = t
		taken += t
	}
	rem := granted - taken
	if rem > 0 {
		// Largest remaining surplus first; ties by name (lenders is already
		// in name order and the sort is stable).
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
