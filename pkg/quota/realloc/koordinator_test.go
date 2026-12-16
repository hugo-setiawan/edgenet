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

// TestWeightedCases covers the behavior that distinguishes SolveWeighted
// from Solve. Values are millicores.
func TestWeightedCases(t *testing.T) {
	cases := []struct {
		name string
		in   []Namespace
		opt  func(*Options)
		want map[string]int64
	}{
		{
			name: "W1 split by weight not need",
			// Solve would give the whole 3000 to a2 (need 3000) and nothing
			// to b1 (need 1000, but the tenant phase of Solve covers it) or
			// would split by need. The weight split gives shares of
			// 4000*2/6 and 4000*4/6, capped at the need.
			in: []Namespace{
				ns("A", "a", 4000, 1000),   // lends 3000
				ns("A", "a2", 2000, 3000),  // needs 1000, weight 2000
				ns("A", "b1", 6000, 10000), // needs 4000, weight 6000
			},
			opt: func(o *Options) { o.TenantFirst = false; o.CrossTenant = false },
			// Pool 3000: shares 1000 and 2000 before capping; b1 gets its
			// 2000, a2 its 1000. All needs met.
			want: map[string]int64{"a": -3000000, "a2": 750000, "b1": 2250000},
		},
		{
			name: "W2 small borrower returns its excess",
			// The borrower with the small weight is capped at its need; the
			// leftover goes to the other borrower, as in the worked example
			// of the Koordinator document.
			in: []Namespace{
				ns("A", "a", 5000, 0),        // lends 5000
				ns("A", "small", 1000, 1500), // needs 500, weight 1000
				ns("A", "big", 9000, 15000),  // needs 6000, weight 9000
			},
			opt: func(o *Options) { o.TenantFirst = false; o.CrossTenant = false },
			// Pool 5000: pass 1 shares 555 (floor 550) and 4449 (floor
			// 4440)... both below need, no cap. Pass continues with the same
			// weights until small reaches 500, then big takes the rest.
			want: map[string]int64{"a": -5000000, "small": 500000, "big": 4500000},
		},
		{
			name: "W3 no tenant phase",
			// Even with TenantFirst, SolveWeighted shares globally: the
			// borrower of tenant B competes with the borrower of tenant A.
			in: []Namespace{
				ns("A", "a", 3000, 0),     // lends 3000
				ns("A", "a2", 2000, 4000), // needs 2000, weight 2000
				ns("B", "b", 2000, 4000),  // needs 2000, weight 2000
			},
			opt: func(o *Options) { o.TenantFirst = true; o.CrossTenant = true },
			// Global pool 3000, equal weights: shares 1500 each, floored to
			// 1500. Both get 1500; quota crosses the tenant boundary even
			// though A could cover a2 alone.
			want: map[string]int64{"a": -3000000, "a2": 1500000, "b": 1500000},
		},
		{
			name: "W4 pool larger than need",
			in: []Namespace{
				ns("A", "a", 2000, 0),     // lends 2000
				ns("A", "a2", 3000, 4000), // needs 1000
			},
			opt:  func(o *Options) { o.TenantFirst = false },
			want: map[string]int64{"a": -1000000, "a2": 1000000},
		},
		{
			name: "W5 zero weights leave nothing to split",
			// All borrowers have q(v) = 0; their demand can never exceed
			// zero quota meaningfully, nothing is lent.
			in: []Namespace{
				ns("A", "a", 3000, 0),
				ns("A", "a2", 0, 2000),
			},
			opt:  func(o *Options) { o.TenantFirst = false },
			want: map[string]int64{"a": 0, "a2": 0},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opt := defaults()
			if c.opt != nil {
				c.opt(&opt)
			}
			res, err := SolveWeighted(c.in, opt)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.Target, c.want) {
				t.Errorf("got %v, want %v", res.Target, c.want)
			}
		})
	}
}

// TestWeightedProperties checks the two invariants and the guarantee on
// random inputs, as TestSolveRandom does for Solve.
func TestWeightedProperties(t *testing.T) {
	rng := rand.New(rand.NewSource(2026))
	for trial := 0; trial < 500; trial++ {
		n := 1 + rng.Intn(8)
		in := make([]Namespace, n)
		for i := range in {
			q := int64(rng.Intn(50)) * 10
			d := int64(rng.Intn(60)) * 10
			in[i] = Namespace{
				Name:     fmt.Sprintf("n%02d", i),
				Tenant:   fmt.Sprintf("t%d", i%2),
				Assigned: q,
				Demand:   d,
			}
		}
		opt := Options{TenantFirst: rng.Intn(2) == 0, CrossTenant: rng.Intn(2) == 0, Granularity: 10}
		res, err := SolveWeighted(in, opt)
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		for _, v := range in {
			d := res.Target[v.Name]
			sum += d
			if v.Assigned+d < min64(v.Assigned, v.Demand) {
				t.Fatalf("trial %d: guarantee broken for %s: q=%d d=%d delta=%d", trial, v.Name, v.Assigned, v.Demand, d)
			}
		}
		if sum != 0 {
			t.Fatalf("trial %d: conservation: sum=%d (%v)", trial, sum, res.Target)
		}
		// A lender never lends below its demand plus headroom.
		for _, v := range in {
			if d := res.Target[v.Name]; d < 0 && v.Assigned+d < v.Demand {
				t.Fatalf("trial %d: lender %s below demand", trial, v.Name)
			}
		}
	}
}

// TestWeightedDeterministic checks that the output depends only on the
// input, not on the order of the namespaces.
func TestWeightedDeterministic(t *testing.T) {
	in := []Namespace{
		ns("A", "a", 3000, 0),
		ns("A", "a2", 2000, 4000),
		ns("B", "b", 2000, 4000),
		ns("B", "b2", 4000, 1000),
	}
	res1, err := SolveWeighted(in, defaults())
	if err != nil {
		t.Fatal(err)
	}
	shuffled := make([]Namespace, len(in))
	copy(shuffled, in)
	rng := rand.New(rand.NewSource(1))
	for trial := 0; trial < 20; trial++ {
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		res2, err := SolveWeighted(shuffled, defaults())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(res1.Target, res2.Target) {
			t.Fatalf("trial %d: order changed the result: %v vs %v", trial, res1.Target, res2.Target)
		}
	}
}
