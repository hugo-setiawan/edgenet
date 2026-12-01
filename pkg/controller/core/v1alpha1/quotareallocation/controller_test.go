package quotareallocation

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/EdgeNet-project/edgenet/pkg/quota/overlay"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
)

func cpu(v string) corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(v)}
}

func int32p(v int32) *int32 { return &v }

func podSpec(cpuRequest string) corev1.PodSpec {
	return corev1.PodSpec{Containers: []corev1.Container{{
		Name:      "c",
		Resources: corev1.ResourceRequirements{Requests: cpu(cpuRequest)},
	}}}
}

// fixture holds the objects of a test cluster, both in a fake clientset and
// in the listers the controller reads from.
type fixture struct {
	t       *testing.T
	objects []runtime.Object
	nsIdx   cache.Indexer
	rqIdx   cache.Indexer
	podIdx  cache.Indexer
	rsIdx   cache.Indexer
	stsIdx  cache.Indexer
	client  *fake.Clientset
}

func newFixture(t *testing.T) *fixture {
	idx := func() cache.Indexer {
		return cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	}
	return &fixture{t: t, nsIdx: idx(), rqIdx: idx(), podIdx: idx(), rsIdx: idx(), stsIdx: idx()}
}

// namespace adds a namespace with its quota. adjustment "" means none;
// assigned "" means the quota has no assigned annotation.
func (f *fixture) namespace(name, tenant, assigned, adjustment, used string) {
	kind := "sub"
	if name == tenant {
		kind = "core"
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"edge-net.io/kind": kind, "edge-net.io/tenant": tenant}}}
	rq := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: kind + "-quota", Namespace: name}}
	if assigned == "" {
		rq.Spec.Hard = cpu("1")
	} else {
		if err := overlay.SetAssigned(rq, cpu(assigned)); err != nil {
			f.t.Fatal(err)
		}
		if adjustment != "" {
			if err := overlay.SetAdjustment(rq, cpu(adjustment)); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	rq.Status.Used = cpu(used)
	f.nsIdx.Add(ns)
	f.rqIdx.Add(rq)
	f.objects = append(f.objects, ns, rq)
}

// replicaSet adds a ReplicaSet that wants desired pods of cpuRequest and has
// current of them.
func (f *fixture) replicaSet(namespace, name string, desired, current int32, cpuRequest string) {
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       appsv1.ReplicaSetSpec{Replicas: int32p(desired), Template: corev1.PodTemplateSpec{Spec: podSpec(cpuRequest)}},
		Status:     appsv1.ReplicaSetStatus{Replicas: current},
	}
	f.rsIdx.Add(rs)
	f.objects = append(f.objects, rs)
}

func (f *fixture) pod(namespace, name string, created time.Time, cpuRequest string) {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, CreationTimestamp: metav1.NewTime(created)},
		Spec:       podSpec(cpuRequest),
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	f.podIdx.Add(p)
	f.objects = append(f.objects, p)
}

func (f *fixture) controller(opt Options) *Controller {
	f.client = fake.NewSimpleClientset(f.objects...)
	if opt.Resources == nil {
		opt.Resources = []corev1.ResourceName{corev1.ResourceCPU}
	}
	if opt.Granularity == nil {
		opt.Granularity = map[corev1.ResourceName]int64{corev1.ResourceCPU: 10}
	}
	c := newController(f.client,
		corelisters.NewNamespaceLister(f.nsIdx), corelisters.NewResourceQuotaLister(f.rqIdx),
		corelisters.NewPodLister(f.podIdx), appslisters.NewReplicaSetLister(f.rsIdx),
		appslisters.NewStatefulSetLister(f.stsIdx), opt)
	c.now = func() time.Time { return time.Unix(0, 0) }
	return c
}

// writes returns "verb namespace" for every write action, in order.
func (f *fixture) writes() []string {
	var out []string
	for _, a := range f.client.Actions() {
		if a.GetVerb() == "get" || a.GetVerb() == "list" || a.GetVerb() == "watch" {
			continue
		}
		res := a.GetResource().Resource
		if a.GetSubresource() != "" {
			res += "/" + a.GetSubresource()
		}
		out = append(out, fmt.Sprintf("%s %s %s", a.GetVerb(), res, a.GetNamespace()))
	}
	return out
}

func (f *fixture) quota(namespace, name string) *corev1.ResourceQuota {
	rq, err := f.client.CoreV1().ResourceQuotas(namespace).Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil {
		f.t.Fatal(err)
	}
	return rq
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// lenderBorrower is R1: a has q = 4 and no demand beyond 1 core used; a2 has
// q = 2, uses 2 and wants 3 more cores.
func lenderBorrower(t *testing.T) *fixture {
	f := newFixture(t)
	f.namespace("a", "a", "4", "", "1")
	f.namespace("a2", "a", "2", "", "2")
	f.replicaSet("a2", "web", 10, 4, "500m")
	return f
}

func TestRoundLendsAndOrdersWrites(t *testing.T) { // C1
	f := lenderBorrower(t)
	c := f.controller(Options{TenantFirst: true, CrossTenant: true, Nudge: true})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"update resourcequotas a",
		"update resourcequotas a2",
		"patch replicasets a2",
	}
	if got := f.writes(); !equalStrings(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	if hard := f.quota("a", "core-quota").Spec.Hard; !overlay.Equal(hard, cpu("1")) {
		t.Errorf("lender hard = %v, want cpu 1", hard)
	}
	if hard := f.quota("a2", "sub-quota").Spec.Hard; !overlay.Equal(hard, cpu("5")) {
		t.Errorf("borrower hard = %v, want cpu 5", hard)
	}
	rs, _ := f.client.AppsV1().ReplicaSets("a2").Get(context.TODO(), "web", metav1.GetOptions{})
	if rs.GetAnnotations()[NudgeAnnotation] == "" {
		t.Error("borrower's ReplicaSet was not nudged")
	}
}

func TestRoundSkipsIncreasesWhenDecreaseFails(t *testing.T) { // C2
	f := lenderBorrower(t)
	c := f.controller(Options{TenantFirst: true, CrossTenant: true})
	f.client.PrependReactor("update", "resourcequotas", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "a" {
			return true, nil, fmt.Errorf("boom")
		}
		return false, nil, nil
	})
	if err := c.Round(context.TODO()); err == nil {
		t.Fatal("expected an error")
	}
	for _, w := range f.writes() {
		if w == "update resourcequotas a2" {
			t.Fatal("borrower was updated although the lender update failed")
		}
	}
}

func TestRoundRetriesOnConflict(t *testing.T) { // C3
	f := lenderBorrower(t)
	c := f.controller(Options{TenantFirst: true, CrossTenant: true})
	conflicts := 0
	f.client.PrependReactor("update", "resourcequotas", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "a" && conflicts == 0 {
			conflicts++
			return true, nil, errors.NewConflict(schema.GroupResource{Resource: "resourcequotas"}, "core-quota", fmt.Errorf("stale"))
		}
		return false, nil, nil
	})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	if hard := f.quota("a2", "sub-quota").Spec.Hard; !overlay.Equal(hard, cpu("5")) {
		t.Errorf("borrower hard = %v, want cpu 5", hard)
	}
}

func TestRoundDryRunWritesNothing(t *testing.T) { // C4
	f := lenderBorrower(t)
	c := f.controller(Options{TenantFirst: true, CrossTenant: true, DryRun: true, Evict: true, Nudge: true})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("dry run wrote %v", w)
	}
}

func TestRoundSkipsQuotaWithoutAssigned(t *testing.T) { // C5
	f := newFixture(t)
	f.namespace("a", "a", "", "", "0")
	f.namespace("a2", "a", "2", "", "2")
	f.replicaSet("a2", "web", 10, 4, "500m")
	c := f.controller(Options{TenantFirst: true, CrossTenant: true})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v, want none", w)
	}
}

func TestRoundEvictsOnlyFormerBorrowers(t *testing.T) { // C6
	f := newFixture(t)
	base := time.Unix(1000, 0)
	// a lent 2 cores to a2, and now needs all 4 back.
	f.namespace("a", "a", "4", "-2", "2")
	f.replicaSet("a", "db", 8, 4, "500m")
	f.namespace("a2", "a", "2", "2", "4")
	for i := 0; i < 8; i++ {
		f.pod("a2", fmt.Sprintf("p%d", i), base.Add(time.Duration(i)*time.Second), "500m")
	}
	c := f.controller(Options{TenantFirst: true, CrossTenant: true, Evict: true})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"update resourcequotas a2", // decrease first
		"create pods/eviction a2",  // newest pods of the former borrower
		"create pods/eviction a2",
		"create pods/eviction a2",
		"create pods/eviction a2",
		"update resourcequotas a", // then the lender gets its quota back
	}
	if got := f.writes(); !equalStrings(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	var evicted []string
	for _, a := range f.client.Actions() {
		if ca, ok := a.(k8stesting.CreateAction); ok && a.GetSubresource() == "eviction" {
			evicted = append(evicted, ca.GetObject().(metav1.Object).GetName())
		}
	}
	if !equalStrings(evicted, []string{"p7", "p6", "p5", "p4"}) {
		t.Errorf("evicted %v, want the four newest pods", evicted)
	}
}

func TestRoundKeepsCurrentTargets(t *testing.T) { // C8
	// Same state as after TestRoundLendsAndOrdersWrites, as seen by a
	// restarted controller: the adjustments are already in place.
	f := newFixture(t)
	f.namespace("a", "a", "4", "-3", "1")
	f.namespace("a2", "a", "2", "3", "5")
	c := f.controller(Options{TenantFirst: true, CrossTenant: true, Evict: true, Nudge: true})
	if err := c.Round(context.TODO()); err != nil {
		t.Fatal(err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v, want none", w)
	}
}

func TestReset(t *testing.T) { // C10
	f := newFixture(t)
	f.namespace("a", "a", "4", "-3", "1")
	f.namespace("a2", "a", "2", "3", "5")
	c := f.controller(Options{TenantFirst: true, CrossTenant: true, Evict: true})
	if err := c.Reset(context.TODO()); err != nil {
		t.Fatal(err)
	}
	want := []string{"update resourcequotas a2", "update resourcequotas a"}
	if got := f.writes(); !equalStrings(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	for ns, name := range map[string]string{"a": "core-quota", "a2": "sub-quota"} {
		rq := f.quota(ns, name)
		adj, err := overlay.Adjustment(rq)
		if err != nil || len(adj) != 0 {
			t.Errorf("%s: adjustment = %v (%v), want none", ns, adj, err)
		}
		assigned, _ := overlay.Assigned(rq)
		if !overlay.Equal(rq.Spec.Hard, assigned) {
			t.Errorf("%s: hard %v != assigned %v", ns, rq.Spec.Hard, assigned)
		}
	}
}
