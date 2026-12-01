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

// Package overlay keeps two values on a ResourceQuota object and derives
// spec.hard from them:
//
//	hard = max(0, assigned + adjustment)    per resource
//
// The assigned quota q(v) is owned by the EdgeNet controllers (tenant
// resource quota and subnamespace). The adjustment delta(v) is owned by the
// quota reallocation controller. Both are stored as JSON annotations. Every
// writer of spec.hard goes through this package, so the writers compute the
// same value and no longer undo each other's changes.
//
// A ResourceQuota without annotations behaves as before: its assigned quota
// is its spec.hard and its adjustment is zero.
package overlay

import (
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	// AssignedAnnotation holds q(v) as a JSON ResourceList.
	AssignedAnnotation = "quota.edge-net.io/assigned"
	// AdjustmentAnnotation holds delta(v) as a JSON ResourceList with
	// signed quantities.
	AdjustmentAnnotation = "quota.edge-net.io/adjustment"
)

// Assigned returns the assigned quota of rq. If the annotation is missing it
// returns a copy of spec.hard, which is what EdgeNet wrote before the
// overlay existed.
func Assigned(rq *corev1.ResourceQuota) (corev1.ResourceList, error) {
	raw, ok := rq.GetAnnotations()[AssignedAnnotation]
	if !ok {
		return rq.Spec.Hard.DeepCopy(), nil
	}
	return decode(raw, AssignedAnnotation)
}

// Adjustment returns the adjustment of rq, or an empty list if there is none.
func Adjustment(rq *corev1.ResourceQuota) (corev1.ResourceList, error) {
	raw, ok := rq.GetAnnotations()[AdjustmentAnnotation]
	if !ok {
		return corev1.ResourceList{}, nil
	}
	return decode(raw, AdjustmentAnnotation)
}

// SetAssigned stores assigned on rq and recomputes spec.hard with the
// current adjustment. rq is modified in place. If the adjustment annotation
// cannot be parsed, rq is left unchanged and an error is returned, so that
// the caller does not write a wrong hard limit.
func SetAssigned(rq *corev1.ResourceQuota, assigned corev1.ResourceList) error {
	adjustment, err := Adjustment(rq)
	if err != nil {
		return err
	}
	return set(rq, assigned, adjustment, AssignedAnnotation, assigned)
}

// SetAdjustment stores adjustment on rq and recomputes spec.hard with the
// current assigned quota. rq is modified in place. If the assigned
// annotation cannot be parsed, rq is left unchanged and an error is
// returned. A missing assigned annotation is written from spec.hard first,
// so the assigned quota is not lost once hard changes.
func SetAdjustment(rq *corev1.ResourceQuota, adjustment corev1.ResourceList) error {
	assigned, err := Assigned(rq)
	if err != nil {
		return err
	}
	if _, ok := rq.GetAnnotations()[AssignedAnnotation]; !ok {
		if err := annotate(rq, AssignedAnnotation, assigned); err != nil {
			return err
		}
	}
	return set(rq, assigned, adjustment, AdjustmentAnnotation, adjustment)
}

// InSync reports whether rq already stores assigned as its assigned quota
// and its spec.hard matches assigned plus its adjustment. Quantities are
// compared by value, so 1 and 1000m are equal. A controller that wants q(v)
// = assigned calls InSync first and SetAssigned plus Update only when it
// returns false.
func InSync(rq *corev1.ResourceQuota, assigned corev1.ResourceList) bool {
	raw, ok := rq.GetAnnotations()[AssignedAnnotation]
	if !ok {
		return false
	}
	stored, err := decode(raw, AssignedAnnotation)
	if err != nil || !Equal(stored, assigned) {
		return false
	}
	adjustment, err := Adjustment(rq)
	if err != nil {
		return false
	}
	return Equal(rq.Spec.Hard, Hard(assigned, adjustment))
}

// Hard returns max(0, assigned + adjustment) for every resource in
// assigned. Resources that appear only in adjustment are ignored.
func Hard(assigned, adjustment corev1.ResourceList) corev1.ResourceList {
	hard := make(corev1.ResourceList, len(assigned))
	for name, q := range assigned {
		h := q.DeepCopy()
		if d, ok := adjustment[name]; ok {
			h.Add(d)
		}
		if h.Sign() < 0 {
			h = *resource.NewQuantity(0, q.Format)
		}
		hard[name] = h
	}
	return hard
}

// Equal reports whether a and b hold the same resources with equal values.
func Equal(a, b corev1.ResourceList) bool {
	if len(a) != len(b) {
		return false
	}
	for name, qa := range a {
		qb, ok := b[name]
		if !ok || qa.Cmp(qb) != 0 {
			return false
		}
	}
	return true
}

func set(rq *corev1.ResourceQuota, assigned, adjustment corev1.ResourceList, key string, value corev1.ResourceList) error {
	if err := annotate(rq, key, value); err != nil {
		return err
	}
	rq.Spec.Hard = Hard(assigned, adjustment)
	return nil
}

func annotate(rq *corev1.ResourceQuota, key string, value corev1.ResourceList) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}
	annotations := rq.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[key] = string(raw)
	rq.SetAnnotations(annotations)
	return nil
}

func decode(raw, key string) (corev1.ResourceList, error) {
	list := corev1.ResourceList{}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("parse annotation %s: %w", key, err)
	}
	return list, nil
}
