package realloc

import (
	"fmt"
	"math/rand"
	"testing"
)

// TestScaleEquivariance checks that multiplying every quantity and the
// granularity by s multiplies every target by s. The benchmark runs on
// scaled quotas and relies on this. Headroom is 0 there; a non-zero headroom
// is rounded up per namespace and is not exactly equivariant.
func TestScaleEquivariance(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for iter := 0; iter < 20000; iter++ {
		n := 1 + rng.Intn(12)
		g := int64(1 + rng.Intn(10))
		s := int64(2 + rng.Intn(9))
		opt := Options{TenantFirst: rng.Intn(2) == 0, CrossTenant: rng.Intn(4) != 0, Granularity: g}
		base := make([]Namespace, n)
		scaled := make([]Namespace, n)
		for i := range base {
			v := Namespace{
				Name:     fmt.Sprintf("ns%02d", i),
				Tenant:   fmt.Sprintf("t%d", rng.Intn(3)),
				Assigned: int64(rng.Intn(500)),
				Demand:   int64(rng.Intn(1000)),
			}
			base[i] = v
			v.Assigned *= s
			v.Demand *= s
			scaled[i] = v
		}
		r1, err := Solve(base, opt)
		if err != nil {
			t.Fatal(err)
		}
		opt.Granularity = g * s
		r2, err := Solve(scaled, opt)
		if err != nil {
			t.Fatal(err)
		}
		for name, d := range r1.Target {
			if r2.Target[name] != d*s {
				t.Fatalf("iter %d s=%d g=%d %s: base %d, scaled %d (want %d)\nbase=%+v",
					iter, s, g, name, d, r2.Target[name], d*s, base)
			}
		}
	}
}

// TestWeightedScaleEquivariance checks that SolveWeighted on a scaled input
// with a scaled granularity gives exactly s times the base adjustments, as
// TestScaleEquivariance does for Solve. The quota scaling argument of the
// paper depends on this.
func TestWeightedScaleEquivariance(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for iter := 0; iter < 20000; iter++ {
		n := 1 + rng.Intn(12)
		g := int64(1 + rng.Intn(10))
		s := int64(2 + rng.Intn(9))
		opt := Options{TenantFirst: rng.Intn(2) == 0, CrossTenant: rng.Intn(4) != 0, Granularity: g}
		base := make([]Namespace, n)
		scaled := make([]Namespace, n)
		for i := range base {
			v := Namespace{
				Name:     fmt.Sprintf("ns%02d", i),
				Tenant:   fmt.Sprintf("t%d", rng.Intn(3)),
				Assigned: int64(rng.Intn(500)),
				Demand:   int64(rng.Intn(1000)),
			}
			base[i] = v
			v.Assigned *= s
			v.Demand *= s
			scaled[i] = v
		}
		r1, err := SolveWeighted(base, opt)
		if err != nil {
			t.Fatal(err)
		}
		opt.Granularity = g * s
		r2, err := SolveWeighted(scaled, opt)
		if err != nil {
			t.Fatal(err)
		}
		for name, d := range r1.Target {
			if r2.Target[name] != d*s {
				t.Fatalf("iter %d s=%d g=%d %s: base %d, scaled %d (want %d)\nbase=%+v",
					iter, s, g, name, d, r2.Target[name], d*s, base)
			}
		}
	}
}
