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

package overlay

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func list(kv ...string) corev1.ResourceList {
	l := corev1.ResourceList{}
	for i := 0; i < len(kv); i += 2 {
		l[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return l
}

func quota(hard corev1.ResourceList, annotations map[string]string) *corev1.ResourceQuota {
	rq := &corev1.ResourceQuota{}
	rq.SetName("core-quota")
	rq.SetAnnotations(annotations)
	rq.Spec.Hard = hard
	return rq
}

func mustEqual(t *testing.T, what string, got, want corev1.ResourceList) {
	t.Helper()
	if !Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// O1-O8 of TESTING_PLAN.md.
func TestOverlay(t *testing.T) {
	t.Run("O1 no annotations", func(t *testing.T) {
		rq := quota(list("cpu", "2"), nil)
		a, err := Assigned(rq)
		if err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "assigned", a, list("cpu", "2"))
		d, err := Adjustment(rq)
		if err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "adjustment", d, list())
	})

	t.Run("O2 set assigned without adjustment", func(t *testing.T) {
		rq := quota(list("cpu", "2"), nil)
		if err := SetAssigned(rq, list("cpu", "3")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "3"))
		if !InSync(rq, list("cpu", "3")) {
			t.Error("not in sync after SetAssigned")
		}
	})

	t.Run("O3 negative adjustment", func(t *testing.T) {
		rq := quota(list("cpu", "3"), nil)
		if err := SetAssigned(rq, list("cpu", "3")); err != nil {
			t.Fatal(err)
		}
		if err := SetAdjustment(rq, list("cpu", "-1")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "2"))
	})

	t.Run("O4 set assigned keeps adjustment", func(t *testing.T) {
		rq := quota(list("cpu", "3"), nil)
		if err := SetAdjustment(rq, list("cpu", "2")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard before", rq.Spec.Hard, list("cpu", "5"))
		if err := SetAssigned(rq, list("cpu", "4")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "6"))
		d, _ := Adjustment(rq)
		mustEqual(t, "adjustment", d, list("cpu", "2"))
		if !InSync(rq, list("cpu", "4")) {
			t.Error("not in sync with the new assigned quota")
		}
		if InSync(rq, list("cpu", "3")) {
			t.Error("in sync with an old assigned quota")
		}
	})

	t.Run("O5 hard is clamped at zero", func(t *testing.T) {
		rq := quota(list("cpu", "1"), nil)
		if err := SetAdjustment(rq, list("cpu", "-2")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "0"))
	})

	t.Run("O6 adjustment for a resource without quota is ignored", func(t *testing.T) {
		rq := quota(list("cpu", "2"), nil)
		if err := SetAdjustment(rq, list("memory", "1Gi")); err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "2"))
	})

	t.Run("O7 broken annotation", func(t *testing.T) {
		rq := quota(list("cpu", "2"), map[string]string{AdjustmentAnnotation: "{not json"})
		if _, err := Adjustment(rq); err == nil {
			t.Error("Adjustment: expected an error")
		}
		if err := SetAssigned(rq, list("cpu", "3")); err == nil {
			t.Error("SetAssigned: expected an error")
		}
		mustEqual(t, "hard after failed SetAssigned", rq.Spec.Hard, list("cpu", "2"))
		if _, ok := rq.GetAnnotations()[AssignedAnnotation]; ok {
			t.Error("SetAssigned wrote an annotation although it failed")
		}
		if InSync(rq, list("cpu", "2")) {
			t.Error("InSync true with a broken annotation")
		}

		rq = quota(list("cpu", "2"), map[string]string{AssignedAnnotation: "[]"})
		if err := SetAdjustment(rq, list("cpu", "1")); err == nil {
			t.Error("SetAdjustment: expected an error")
		}
	})

	t.Run("O8 units compare by value", func(t *testing.T) {
		rq := quota(nil, nil)
		if err := SetAssigned(rq, list("cpu", "1", "memory", "1Gi")); err != nil {
			t.Fatal(err)
		}
		if !InSync(rq, list("cpu", "1000m", "memory", "1024Mi")) {
			t.Error("1/1Gi and 1000m/1024Mi should be equal")
		}
	})

	t.Run("missing assigned annotation is written before hard changes", func(t *testing.T) {
		rq := quota(list("cpu", "2"), nil)
		if err := SetAdjustment(rq, list("cpu", "1")); err != nil {
			t.Fatal(err)
		}
		a, err := Assigned(rq)
		if err != nil {
			t.Fatal(err)
		}
		mustEqual(t, "assigned", a, list("cpu", "2"))
		mustEqual(t, "hard", rq.Spec.Hard, list("cpu", "3"))
	})

	t.Run("hard without annotation is not in sync", func(t *testing.T) {
		rq := quota(list("cpu", "2"), nil)
		if InSync(rq, list("cpu", "2")) {
			t.Error("a quota without the assigned annotation must be rewritten once")
		}
	})
}
