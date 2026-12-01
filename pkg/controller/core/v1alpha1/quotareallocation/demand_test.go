package quotareallocation

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func rs(desired, current int32, spec corev1.PodSpec) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{
		Spec:   appsv1.ReplicaSetSpec{Replicas: int32p(desired), Template: corev1.PodTemplateSpec{Spec: spec}},
		Status: appsv1.ReplicaSetStatus{Replicas: current},
	}
}

// E1-E6 of TESTING_PLAN.md. Values in millicores.
func TestMissingAmount(t *testing.T) {
	sts := &appsv1.StatefulSet{
		Spec:   appsv1.StatefulSetSpec{Replicas: int32p(4), Template: corev1.PodTemplateSpec{Spec: podSpec("500m")}},
		Status: appsv1.StatefulSetStatus{Replicas: 2},
	}
	multi := corev1.PodSpec{
		InitContainers: []corev1.Container{{Resources: corev1.ResourceRequirements{Requests: cpu("700m")}}},
		Containers: []corev1.Container{
			{Resources: corev1.ResourceRequirements{Requests: cpu("200m")}},
			{Resources: corev1.ResourceRequirements{Requests: cpu("300m")}},
		},
	}
	cases := []struct {
		name string
		rss  []*appsv1.ReplicaSet
		stss []*appsv1.StatefulSet
		want int64
	}{
		{"E1 two pods missing", []*appsv1.ReplicaSet{rs(5, 3, podSpec("500m"))}, nil, 1000},
		{"E2 scaling down counts 0", []*appsv1.ReplicaSet{rs(3, 5, podSpec("500m"))}, nil, 0},
		{"E3 two ReplicaSets add up", []*appsv1.ReplicaSet{rs(2, 1, podSpec("500m")), rs(3, 1, podSpec("250m"))}, nil, 1000},
		{"E4 StatefulSet", nil, []*appsv1.StatefulSet{sts}, 1000},
		{"E5 init container is larger", []*appsv1.ReplicaSet{rs(1, 0, multi)}, nil, 700},
		{"E6 zero replicas", []*appsv1.ReplicaSet{rs(0, 0, podSpec("500m"))}, nil, 0},
	}
	for _, tc := range cases {
		if got := missingAmount(corev1.ResourceCPU, tc.rss, tc.stss); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestPodAmount(t *testing.T) {
	spec := corev1.PodSpec{
		Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		}}},
		Overhead: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
	}
	// A missing request defaults to the limit; overhead is added.
	if got := podAmount(&spec, corev1.ResourceRequestsCPU); got != 1000 {
		t.Errorf("requests.cpu = %d, want 1000", got)
	}
	if got := podAmount(&spec, corev1.ResourceMemory); got != (1<<30)+(64<<20) {
		t.Errorf("memory = %d", got)
	}
	if got := podAmount(&spec, corev1.ResourcePods); got != 0 {
		t.Errorf("pods = %d, want 0", got)
	}
}

func TestSelectEvictions(t *testing.T) {
	base := time.Unix(1000, 0)
	pod := func(name string, age int, prio int32, cpuRequest string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(base.Add(time.Duration(age) * time.Second))},
			Spec: podSpec(cpuRequest), Status: corev1.PodStatus{Phase: corev1.PodRunning}}
		p.Spec.Priority = &prio
		return p
	}
	names := func(ps []*corev1.Pod) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}
	res := []corev1.ResourceName{corev1.ResourceCPU}

	// V1: used 3, hard 2, pods of 0.5: the two newest go.
	pods := []*corev1.Pod{pod("p0", 0, 0, "500m"), pod("p1", 1, 0, "500m"), pod("p2", 2, 0, "500m"),
		pod("p3", 3, 0, "500m"), pod("p4", 4, 0, "500m"), pod("p5", 5, 0, "500m")}
	if got := names(selectEvictions(pods, cpu("2"), res)); !equalStrings(got, []string{"p5", "p4"}) {
		t.Errorf("V1: got %v", got)
	}

	// V2: lowest priority first, then newest.
	pods = []*corev1.Pod{pod("old-low", 0, -1, "1"), pod("new-high", 5, 10, "1"), pod("new-low", 4, -1, "1")}
	if got := names(selectEvictions(pods, cpu("1"), res)); !equalStrings(got, []string{"new-low", "old-low"}) {
		t.Errorf("V2: got %v", got)
	}

	// V4: terminating and finished pods are not counted or picked.
	now := metav1.NewTime(base)
	term := pod("terminating", 9, 0, "1")
	term.DeletionTimestamp = &now
	done := pod("done", 8, 0, "1")
	done.Status.Phase = corev1.PodSucceeded
	pods = []*corev1.Pod{pod("a", 0, 0, "1"), term, done}
	if got := selectEvictions(pods, cpu("1"), res); len(got) != 0 {
		t.Errorf("V4: got %v, want none", names(got))
	}
}
