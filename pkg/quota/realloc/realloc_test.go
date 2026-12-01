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

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

// ns builds a namespace with CPU values given in cores, stored as millicores.
func ns(tenant, name string, q, d float64) Namespace {
	return Namespace{Name: name, Tenant: tenant, Assigned: int64(q * 1000), Demand: int64(d * 1000)}
}

func defaults() Options {
	return Options{TenantFirst: true, CrossTenant: true, Granularity: 10}
}

// TestSolveCases covers R1-R11 of TESTING_PLAN.md. Values are millicores.
func TestSolveCases(t *testing.T) {
	cases := []struct {
		name    string
		in      []Namespace
		opt     func(*Options)
		want    map[string]int64
		changed bool
	}{
		{
			name:    "R1 one lender one borrower",
			in:      []Namespace{ns("A", "a", 4, 1), ns("A", "a2", 2, 5)},
			want:    map[string]int64{"a": -3000, "a2": 3000},
			changed: true,
		},
		{
			name:    "R2 cross-tenant split by need",
			in:      []Namespace{ns("A", "a", 4, 3), ns("B", "b", 2, 4), ns("B", "b1", 2, 4)},
			want:    map[string]int64{"a": -1000, "b": 500, "b1": 500},
			changed: true,
		},
		{
			name:    "R3 tenant first",
			in:      []Namespace{ns("A", "a", 4, 2), ns("A", "a2", 2, 4), ns("C", "c1", 2, 4)},
			want:    map[string]int64{"a": -2000, "a2": 2000, "c1": 0},
			changed: true,
		},
		{
			name:    "R4 tenant first off",
			in:      []Namespace{ns("A", "a", 4, 2), ns("A", "a2", 2, 4), ns("C", "c1", 2, 4)},
			opt:     func(o *Options) { o.TenantFirst = false },
			want:    map[string]int64{"a": -2000, "a2": 1000, "c1": 1000},
			changed: true,
		},
		{
			name:    "R5 cross tenant off, no lender in tenant",
			in:      []Namespace{ns("A", "a2", 2, 4), ns("C", "c", 4, 1)},
			opt:     func(o *Options) { o.CrossTenant = false },
			want:    map[string]int64{"a2": 0, "c": 0},
			changed: false,
		},
		{
			name: "R6 rounding to granularity",
			in: []Namespace{ns("A", "a", 4, 3),
				ns("B", "b", 2, 4), ns("B", "b1", 2, 4), ns("B", "b2", 2, 4)},
			want:    map[string]int64{"a": -990, "b": 330, "b1": 330, "b2": 330},
			changed: true,
		},
		{
			name:    "R7 all under quota",
			in:      []Namespace{ns("A", "a", 4, 1), ns("B", "b", 2, 1)},
			want:    map[string]int64{"a": 0, "b": 0},
			changed: false,
		},
		{
			name:    "R8 all over quota",
			in:      []Namespace{ns("A", "a", 4, 5), ns("B", "b", 2, 3)},
			want:    map[string]int64{"a": 0, "b": 0},
			changed: false,
		},
		{
			name:    "R9 no demand lends everything",
			in:      []Namespace{ns("A", "a", 4, 0), ns("A", "a2", 2, 8)},
			want:    map[string]int64{"a": -4000, "a2": 4000},
			changed: true,
		},
		{
			name:    "R10 headroom",
			in:      []Namespace{ns("A", "a", 4, 1), ns("A", "a2", 2, 5)},
			opt:     func(o *Options) { o.HeadroomPermille = 250 },
			want:    map[string]int64{"a": -2000, "a2": 2000},
			changed: true,
		},
		{
			name: "R11 change below min step is suppressed",
			in: []Namespace{
				{Name: "a", Tenant: "A", Assigned: 4000, Demand: 1000, Adjustment: -2995},
				{Name: "a2", Tenant: "A", Assigned: 2000, Demand: 5000, Adjustment: 2995},
			},
			opt:     func(o *Options) { o.MinStep = 10 },
			want:    map[string]int64{"a": -2995, "a2": 2995},
			changed: false,
		},
		{
			name: "min step does not hide a broken guarantee",
			in: []Namespace{
				{Name: "a", Tenant: "A", Assigned: 4000, Demand: 1005, Adjustment: -2999},
				{Name: "a2", Tenant: "A", Assigned: 2000, Demand: 5000, Adjustment: 2999},
			},
			opt:     func(o *Options) { o.MinStep = 100 },
			want:    map[string]int64{"a": -2990, "a2": 2990},
			changed: true,
		},
		{
			name: "C9 deleted lender: remaining adjustments return to zero sum",
			in: []Namespace{
				{Name: "a2", Tenant: "A", Assigned: 2000, Demand: 5000, Adjustment: 3000},
			},
			opt:     func(o *Options) { o.MinStep = 1000000 },
			want:    map[string]int64{"a2": 0},
			changed: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opt := defaults()
			if tc.opt != nil {
				tc.opt(&opt)
			}
			got, err := Solve(tc.in, opt)
			if err != nil {
				t.Fatalf("Solve: %v", err)
			}
			if !reflect.DeepEqual(got.Target, tc.want) {
				t.Errorf("target = %v, want %v", got.Target, tc.want)
			}
			if got.Changed != tc.changed {
				t.Errorf("changed = %v, want %v", got.Changed, tc.changed)
			}
		})
	}
}

// TestSolveResourcesIndependent is R12: CPU and memory are solved by separate
// calls, so a namespace can lend one resource while it borrows the other.
func TestSolveResourcesIndependent(t *testing.T) {
	const gib = int64(1) << 30
	cpu := []Namespace{
		{Name: "a", Tenant: "A", Assigned: 2000, Demand: 3000}, // cpu profile: over on CPU
		{Name: "a1", Tenant: "A", Assigned: 3000, Demand: 1500},
	}
	mem := []Namespace{
		{Name: "a", Tenant: "A", Assigned: 4 * gib, Demand: 3 * gib}, // under on memory
		{Name: "a1", Tenant: "A", Assigned: 6 * gib, Demand: 12 * gib},
	}
	rc, err := Solve(cpu, defaults())
	if err != nil {
		t.Fatal(err)
	}
	mopt := defaults()
	mopt.Granularity = 1 << 20
	rm, err := Solve(mem, mopt)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Target["a"] != 1000 || rc.Target["a1"] != -1000 {
		t.Errorf("cpu target = %v", rc.Target)
	}
	if rm.Target["a"] != -gib || rm.Target["a1"] != gib {
		t.Errorf("memory target = %v", rm.Target)
	}
}

func TestSolveRejectsBadInput(t *testing.T) {
	bad := []struct {
		name string
		in   []Namespace
		opt  Options
	}{
		{"zero granularity", []Namespace{ns("A", "a", 1, 1)}, Options{}},
		{"headroom above 1000", []Namespace{ns("A", "a", 1, 1)}, Options{Granularity: 1, HeadroomPermille: 1001}},
		{"duplicate name", []Namespace{ns("A", "a", 1, 1), ns("B", "a", 1, 1)}, Options{Granularity: 1}},
		{"negative demand", []Namespace{{Name: "a", Assigned: 1, Demand: -1}}, Options{Granularity: 1}},
	}
	for _, tc := range bad {
		if _, err := Solve(tc.in, tc.opt); err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}
}

// TestSolveProperties checks the properties listed in TESTING_PLAN.md L1.2 on
// random instances.
func TestSolveProperties(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const instances = 20000
	for k := 0; k < instances; k++ {
		in, opt := randomInstance(rng)
		res, err := Solve(in, opt)
		if err != nil {
			t.Fatalf("instance %d: %v", k, err)
		}
		if msg := checkProperties(in, opt, res); msg != "" {
			t.Fatalf("instance %d: %s\ninput: %+v\noptions: %+v\nresult: %+v", k, msg, in, opt, res)
		}

		// Same input in another order gives the same output.
		shuffled := append([]Namespace(nil), in...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		res2, err := Solve(shuffled, opt)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(res, res2) {
			t.Fatalf("instance %d: output depends on input order", k)
		}
	}
}

func randomInstance(rng *rand.Rand) ([]Namespace, Options) {
	opt := Options{
		TenantFirst: rng.Intn(2) == 0,
		CrossTenant: rng.Intn(4) != 0,
		Granularity: []int64{1, 10, 100, 1 << 20}[rng.Intn(4)],
	}
	if rng.Intn(3) == 0 {
		opt.HeadroomPermille = rng.Int63n(1001)
	}
	if rng.Intn(3) == 0 {
		opt.MinStep = rng.Int63n(500)
	}
	// Large values exercise the 128-bit products (memory in bytes).
	scale := []int64{10000, 1 << 36}[rng.Intn(2)]
	n := 1 + rng.Intn(50)
	tenants := 1 + rng.Intn(10)
	in := make([]Namespace, n)
	for i := range in {
		in[i] = Namespace{
			Name:     fmt.Sprintf("ns-%02d", i),
			Tenant:   fmt.Sprintf("t-%d", rng.Intn(tenants)),
			Assigned: rng.Int63n(scale),
			Demand:   rng.Int63n(2 * scale),
		}
	}
	// Sometimes start from the result of an earlier round with other
	// demands, as the controller does.
	if rng.Intn(2) == 0 {
		prev := make([]Namespace, n)
		copy(prev, in)
		for i := range prev {
			prev[i].Demand = rng.Int63n(2 * scale)
		}
		if r, err := Solve(prev, opt); err == nil {
			for i := range in {
				in[i].Adjustment = r.Target[in[i].Name]
			}
		}
	}
	return in, opt
}

func checkProperties(in []Namespace, opt Options, res Result) string {
	var sum int64
	for _, v := range in {
		sum += res.Target[v.Name]
	}
	if sum != 0 {
		return fmt.Sprintf("sum of targets = %d, want 0", sum)
	}
	if len(res.Target) != len(in) {
		return "target has the wrong number of namespaces"
	}
	for _, v := range in {
		if v.Assigned+res.Target[v.Name] < min64(v.Assigned, v.Demand) {
			return fmt.Sprintf("%s: guarantee broken", v.Name)
		}
	}
	if !res.Changed {
		for _, v := range in {
			if res.Target[v.Name] != v.Adjustment {
				return "unchanged result differs from current adjustments"
			}
		}
		return ""
	}

	surplusSum, needSum := map[string]int64{}, map[string]int64{}
	var totalS, totalN int64
	for _, v := range in {
		d := res.Target[v.Name]
		headroom := mulDivCeil(v.Assigned, opt.HeadroomPermille, 1000)
		s := floorTo(max64(0, v.Assigned-v.Demand-headroom), opt.Granularity)
		n := max64(0, v.Demand-v.Assigned)
		surplusSum[v.Tenant] += s
		needSum[v.Tenant] += n
		totalS += s
		totalN += n
		switch {
		case d > 0 && (d > n || s > 0):
			return fmt.Sprintf("%s: borrows %d with need %d, surplus %d", v.Name, d, n, s)
		case d < 0 && (-d > s || n > 0):
			return fmt.Sprintf("%s: lends %d with surplus %d, need %d", v.Name, -d, s, n)
		case d < -v.Assigned:
			return fmt.Sprintf("%s: lends more than its quota", v.Name)
		case v.Assigned+d < min64(v.Assigned, v.Demand+headroom):
			return fmt.Sprintf("%s: headroom not kept", v.Name)
		}
	}

	// Enough supply: every need is met up to rounding (one step of g per
	// matching phase).
	for _, v := range in {
		n := max64(0, v.Demand-v.Assigned)
		if n == 0 {
			continue
		}
		short := n - res.Target[v.Name]
		if opt.CrossTenant && totalS >= totalN && short >= 2*opt.Granularity {
			return fmt.Sprintf("%s: short by %d although supply covers need", v.Name, short)
		}
		if !opt.CrossTenant && opt.TenantFirst && surplusSum[v.Tenant] >= needSum[v.Tenant] && short >= opt.Granularity {
			return fmt.Sprintf("%s: short by %d although its tenant covers need", v.Name, short)
		}
		if !opt.CrossTenant && !opt.TenantFirst && res.Target[v.Name] != 0 {
			return "quota moved with both phases off"
		}
	}
	if !opt.CrossTenant {
		byTenant := map[string]int64{}
		for _, v := range in {
			byTenant[v.Tenant] += res.Target[v.Name]
		}
		for tenant, s := range byTenant {
			if s != 0 {
				return fmt.Sprintf("tenant %s: quota crossed a tenant boundary (%d)", tenant, s)
			}
		}
	}
	return ""
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func BenchmarkSolve(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 10000} {
		b.Run(fmt.Sprintf("namespaces=%d", n), func(b *testing.B) {
			rng := rand.New(rand.NewSource(2))
			in := make([]Namespace, n)
			for i := range in {
				in[i] = Namespace{
					Name:     fmt.Sprintf("ns-%05d", i),
					Tenant:   fmt.Sprintf("t-%d", i%(n/5+1)),
					Assigned: rng.Int63n(4000),
					Demand:   rng.Int63n(8000),
				}
			}
			opt := defaults()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := Solve(in, opt); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
