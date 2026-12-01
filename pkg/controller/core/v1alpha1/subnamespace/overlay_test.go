package subnamespace

import (
	"context"
	"testing"

	corev1alpha1 "github.com/EdgeNet-project/edgenet/pkg/apis/core/v1alpha1"
	"github.com/EdgeNet-project/edgenet/pkg/quota/overlay"
	"github.com/EdgeNet-project/edgenet/pkg/util"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
)

// TestReturnParentQuotaKeepsAdjustment checks that deleting a subnamespace
// returns its allocation to the parent's assigned quota and keeps the
// parent's reallocation adjustment.
func TestReturnParentQuotaKeepsAdjustment(t *testing.T) {
	c := &Controller{kubeclientset: kubeclientset, edgenetclientset: edgenetclientset, recorder: record.NewFakeRecorder(10)}
	cpu := func(v string) corev1.ResourceList {
		return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(v)}
	}
	subnamespace := &corev1alpha1.SubNamespace{
		ObjectMeta: metav1.ObjectMeta{Name: "child", Namespace: "parent"},
		Spec: corev1alpha1.SubNamespaceSpec{
			Workspace: &corev1alpha1.Workspace{ResourceAllocation: cpu("1")},
		},
	}

	cases := map[string]struct {
		adjustment string // "" means no annotations at all
		wantHard   string
	}{
		"no annotations": {"", "3"},
		"borrowing":      {"1", "4"},
		"lending":        {"-1", "2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			namespace := "overlay-" + util.GenerateRandomString(6)
			rq := &corev1.ResourceQuota{}
			rq.SetName("core-quota")
			rq.SetNamespace(namespace)
			rq.Spec.Hard = cpu("2")
			if tc.adjustment != "" {
				util.OK(t, overlay.SetAdjustment(rq, cpu(tc.adjustment)))
			}
			created, err := kubeclientset.CoreV1().ResourceQuotas(namespace).Create(context.TODO(), rq, metav1.CreateOptions{})
			util.OK(t, err)

			util.Equals(t, true, c.returnParentResourceQuota(subnamespace.DeepCopy(), created))

			got, err := kubeclientset.CoreV1().ResourceQuotas(namespace).Get(context.TODO(), "core-quota", metav1.GetOptions{})
			util.OK(t, err)
			assigned, err := overlay.Assigned(got)
			util.OK(t, err)
			util.Equals(t, true, overlay.Equal(assigned, cpu("3")))
			util.Equals(t, true, overlay.Equal(got.Spec.Hard, cpu(tc.wantHard)))
		})
	}
}
