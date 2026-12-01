package tenantresourcequota

import (
	"context"
	"testing"

	"github.com/EdgeNet-project/edgenet/pkg/quota/overlay"
	"github.com/EdgeNet-project/edgenet/pkg/util"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	testclient "k8s.io/client-go/kubernetes/fake"
)

// TestTuneResourceQuotaKeepsAdjustment checks that the TRQ controller writes
// the assigned quota through the overlay: a reallocation adjustment survives
// a reconcile, and a quota without annotations ends up as before.
func TestTuneResourceQuotaKeepsAdjustment(t *testing.T) {
	c := &Controller{kubeclientset: kubeclientset, edgenetclientset: edgenetclientset}
	cpu := func(v string) corev1.ResourceList {
		return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(v)}
	}
	newQuota := func(namespace string, prepare func(*corev1.ResourceQuota)) {
		t.Helper()
		kubeclientset.CoreV1().Namespaces().Create(context.TODO(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
		rq := &corev1.ResourceQuota{}
		rq.SetName("core-quota")
		rq.Spec.Hard = cpu("4")
		prepare(rq)
		_, err := kubeclientset.CoreV1().ResourceQuotas(namespace).Create(context.TODO(), rq, metav1.CreateOptions{})
		util.OK(t, err)
	}
	get := func(namespace string) *corev1.ResourceQuota {
		t.Helper()
		rq, err := kubeclientset.CoreV1().ResourceQuotas(namespace).Get(context.TODO(), "core-quota", metav1.GetOptions{})
		util.OK(t, err)
		return rq
	}

	quotaUpdates := func(namespace string) int {
		n := 0
		for _, a := range kubeclientset.(*testclient.Clientset).Actions() {
			if a.GetVerb() == "update" && a.GetResource().Resource == "resourcequotas" && a.GetNamespace() == namespace {
				n++
			}
		}
		return n
	}

	cases := map[string]struct {
		prepare   func(*corev1.ResourceQuota)
		assigned  string
		wantHard  string
		wantDelta string
	}{
		"no annotations, same quota": {func(*corev1.ResourceQuota) {}, "4", "4", ""},
		"no annotations, new quota":  {func(*corev1.ResourceQuota) {}, "6", "6", ""},
		"lending, same quota": {func(rq *corev1.ResourceQuota) {
			util.OK(t, overlay.SetAdjustment(rq, cpu("-1")))
		}, "4", "3", "-1"},
		"lending, quota raised by admin": {func(rq *corev1.ResourceQuota) {
			util.OK(t, overlay.SetAdjustment(rq, cpu("-1")))
		}, "6", "5", "-1"},
		"borrowing, quota lowered by admin": {func(rq *corev1.ResourceQuota) {
			util.OK(t, overlay.SetAdjustment(rq, cpu("2")))
		}, "3", "5", "2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			namespace := "overlay-" + util.GenerateRandomString(6)
			newQuota(namespace, tc.prepare)
			_, failed := c.tuneResourceQuota(namespace, "core", cpu(tc.assigned))
			util.Equals(t, false, failed)

			rq := get(namespace)
			util.Equals(t, true, overlay.Equal(rq.Spec.Hard, cpu(tc.wantHard)))
			assigned, err := overlay.Assigned(rq)
			util.OK(t, err)
			util.Equals(t, true, overlay.Equal(assigned, cpu(tc.assigned)))
			delta, err := overlay.Adjustment(rq)
			util.OK(t, err)
			if tc.wantDelta == "" {
				util.Equals(t, 0, len(delta))
			} else {
				util.Equals(t, true, overlay.Equal(delta, cpu(tc.wantDelta)))
			}

			// A second reconcile with the same quota writes nothing.
			before := quotaUpdates(namespace)
			_, failed = c.tuneResourceQuota(namespace, "core", cpu(tc.assigned))
			util.Equals(t, false, failed)
			util.Equals(t, before, quotaUpdates(namespace))
		})
	}
}
