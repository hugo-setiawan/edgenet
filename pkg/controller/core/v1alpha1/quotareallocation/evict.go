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
	"sort"

	corev1 "k8s.io/api/core/v1"
)

// selectEvictions returns the pods to evict so that the active pods of a
// namespace fit into hard, for the given quota resources. Pods that are
// terminating or finished are not counted and never picked. Pods are picked
// lowest priority first, then newest first, then by name.
func selectEvictions(pods []*corev1.Pod, hard corev1.ResourceList, resources []corev1.ResourceName) []*corev1.Pod {
	var active []*corev1.Pod
	used := make(map[corev1.ResourceName]int64, len(resources))
	for _, p := range pods {
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		active = append(active, p)
		for _, r := range resources {
			used[r] += podAmount(&p.Spec, r)
		}
	}
	over := func() bool {
		for _, r := range resources {
			h, ok := hard[r]
			if ok && used[r] > toInt(r, h) {
				return true
			}
		}
		return false
	}
	if !over() {
		return nil
	}

	sort.SliceStable(active, func(i, j int) bool {
		pi, pj := priority(active[i]), priority(active[j])
		if pi != pj {
			return pi < pj
		}
		ti, tj := active[i].CreationTimestamp, active[j].CreationTimestamp
		if !ti.Equal(&tj) {
			return tj.Before(&ti)
		}
		return active[i].Name < active[j].Name
	})
	var picked []*corev1.Pod
	for _, p := range active {
		if !over() {
			break
		}
		picked = append(picked, p)
		for _, r := range resources {
			used[r] -= podAmount(&p.Spec, r)
		}
	}
	return picked
}

func priority(p *corev1.Pod) int32 {
	if p.Spec.Priority != nil {
		return *p.Spec.Priority
	}
	return 0
}
