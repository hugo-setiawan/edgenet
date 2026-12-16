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

package quotareallocation

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// isCPU reports whether a quota resource name counts CPU. CPU amounts are
// handled in millicores, everything else in its base unit (bytes for
// memory).
func isCPU(name corev1.ResourceName) bool {
	return name == corev1.ResourceCPU || name == corev1.ResourceRequestsCPU || name == corev1.ResourceLimitsCPU
}

// toInt converts a quantity of the given quota resource to the integer unit
// used by the reallocation algorithm.
func toInt(name corev1.ResourceName, q resource.Quantity) int64 {
	if isCPU(name) {
		return q.MilliValue()
	}
	return q.Value()
}

// fromInt is the inverse of toInt.
func fromInt(name corev1.ResourceName, v int64) resource.Quantity {
	if isCPU(name) {
		return *resource.NewMilliQuantity(v, resource.DecimalSI)
	}
	return *resource.NewQuantity(v, resource.BinarySI)
}

// podAmount returns how much one pod with the given spec counts against the
// quota resource name, in the unit of toInt. It follows the Kubernetes rule
// for effective requests: the larger of the largest init container and the
// sum of the app containers, plus the pod overhead. Resource names that are
// not CPU or memory count as 0.
func podAmount(spec *corev1.PodSpec, name corev1.ResourceName) int64 {
	var base corev1.ResourceName
	limits := false
	switch name {
	case corev1.ResourceCPU, corev1.ResourceRequestsCPU:
		base = corev1.ResourceCPU
	case corev1.ResourceMemory, corev1.ResourceRequestsMemory:
		base = corev1.ResourceMemory
	case corev1.ResourceLimitsCPU:
		base, limits = corev1.ResourceCPU, true
	case corev1.ResourceLimitsMemory:
		base, limits = corev1.ResourceMemory, true
	default:
		return 0
	}
	get := func(c corev1.Container) int64 {
		list := c.Resources.Requests
		if limits {
			list = c.Resources.Limits
		} else if _, ok := list[base]; !ok {
			// Kubernetes defaults a missing request to the limit.
			list = c.Resources.Limits
		}
		if q, ok := list[base]; ok {
			return toInt(name, q)
		}
		return 0
	}
	var sum, initMax int64
	for _, c := range spec.Containers {
		sum += get(c)
	}
	for _, c := range spec.InitContainers {
		if v := get(c); v > initMax {
			initMax = v
		}
	}
	if initMax > sum {
		sum = initMax
	}
	if q, ok := spec.Overhead[base]; ok {
		sum += toInt(name, q)
	}
	return sum
}

// missingAmount is the demand of the pods that the workload controllers in a
// namespace want to create but have not created yet: for every ReplicaSet
// and StatefulSet, max(0, desired - current) replicas times the amount of
// one pod.
func missingAmount(name corev1.ResourceName, replicaSets []*appsv1.ReplicaSet, statefulSets []*appsv1.StatefulSet) int64 {
	var total int64
	add := func(desired *int32, current int32, spec *corev1.PodSpec) {
		want := int32(1)
		if desired != nil {
			want = *desired
		}
		if missing := want - current; missing > 0 {
			total += int64(missing) * podAmount(spec, name)
		}
	}
	for _, rs := range replicaSets {
		add(rs.Spec.Replicas, rs.Status.Replicas, &rs.Spec.Template.Spec)
	}
	for _, sts := range statefulSets {
		add(sts.Spec.Replicas, sts.Status.Replicas, &sts.Spec.Template.Spec)
	}
	return total
}
