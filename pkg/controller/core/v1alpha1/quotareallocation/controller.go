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

// Package quotareallocation runs the dynamic quota reallocation: every
// interval it estimates the demand of every core namespace and subnamespace,
// computes target adjustments with pkg/quota/realloc, and writes them to the
// ResourceQuota objects through pkg/quota/overlay.
//
// Within a round, decreases are written before increases, and the increases
// are skipped if any decrease fails. So the sum of the hard limits never
// exceeds the sum of the assigned quotas, even in the middle of a round. A
// round keeps no state of its own: the next round starts again from the
// adjustments stored in the annotations.
package quotareallocation

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/EdgeNet-project/edgenet/pkg/quota/overlay"
	"github.com/EdgeNet-project/edgenet/pkg/quota/realloc"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	kubeinformers "k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog"
)

// NudgeAnnotation is set on a ReplicaSet whose namespace received more
// quota, so that the ReplicaSet controller syncs it at once instead of
// waiting for the end of its backoff after a quota rejection.
const NudgeAnnotation = "quota.edge-net.io/nudge"

// Options configures the controller.
type Options struct {
	// Interval between two rounds (tau in the paper).
	Interval time.Duration
	// Algorithm selects the reallocation algorithm. "proportional" is the
	// need-proportional matching of the paper, "weighted" is the
	// weight-proportional runtime quota computation of Koordinator's
	// multi-hierarchy elastic quota management.
	Algorithm string
	// Resources are the quota resources that are reallocated, for example
	// cpu and memory. Other resources in a quota are never changed.
	Resources []corev1.ResourceName
	// Granularity and MinStep per resource, in millicores for CPU and in
	// the base unit (bytes) otherwise. A missing granularity is 1.
	Granularity map[corev1.ResourceName]int64
	MinStep     map[corev1.ResourceName]int64
	// HeadroomPermille, TenantFirst and CrossTenant are passed to
	// realloc.Solve.
	HeadroomPermille int64
	TenantFirst      bool
	CrossTenant      bool
	// Evict pods of a namespace that was borrowing when its hard limit
	// drops below its usage.
	Evict bool
	// Nudge ReplicaSets of namespaces whose hard limit went up.
	Nudge bool
	// DryRun computes and logs every round but writes nothing.
	DryRun bool
}

// Controller runs reallocation rounds.
type Controller struct {
	kubeclientset kubernetes.Interface
	namespaces    corelisters.NamespaceLister
	quotas        corelisters.ResourceQuotaLister
	pods          corelisters.PodLister
	replicaSets   appslisters.ReplicaSetLister
	statefulSets  appslisters.StatefulSetLister
	synced        []cache.InformerSynced
	opt           Options
	now           func() time.Time
}

// NewController creates a controller that reads from the given informer
// factory. The factory must be started by the caller.
func NewController(kubeclientset kubernetes.Interface, factory kubeinformers.SharedInformerFactory, opt Options) *Controller {
	ns := factory.Core().V1().Namespaces()
	rq := factory.Core().V1().ResourceQuotas()
	pods := factory.Core().V1().Pods()
	rs := factory.Apps().V1().ReplicaSets()
	sts := factory.Apps().V1().StatefulSets()
	c := newController(kubeclientset, ns.Lister(), rq.Lister(), pods.Lister(), rs.Lister(), sts.Lister(), opt)
	c.synced = []cache.InformerSynced{ns.Informer().HasSynced, rq.Informer().HasSynced,
		pods.Informer().HasSynced, rs.Informer().HasSynced, sts.Informer().HasSynced}
	return c
}

func newController(kubeclientset kubernetes.Interface, namespaces corelisters.NamespaceLister, quotas corelisters.ResourceQuotaLister,
	pods corelisters.PodLister, replicaSets appslisters.ReplicaSetLister, statefulSets appslisters.StatefulSetLister, opt Options) *Controller {
	return &Controller{
		kubeclientset: kubeclientset,
		namespaces:    namespaces,
		quotas:        quotas,
		pods:          pods,
		replicaSets:   replicaSets,
		statefulSets:  statefulSets,
		opt:           opt,
		now:           time.Now,
	}
}

// Run waits for the informer caches and then runs a round every interval
// until ctx is done.
func (c *Controller) Run(ctx context.Context) error {
	klog.Info("Starting quota reallocation controller")
	if ok := cache.WaitForCacheSync(ctx.Done(), c.synced...); !ok {
		return fmt.Errorf("failed to wait for caches to sync")
	}
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		start := time.Now()
		if err := c.Round(ctx); err != nil {
			klog.Errorf("round failed: %v", err)
		}
		klog.Infof("round done in %dus", time.Since(start).Microseconds())
	}, c.opt.Interval)
	return nil
}

// WaitForCacheSync blocks until the informer caches have synced.
func (c *Controller) WaitForCacheSync(ctx context.Context) bool {
	return cache.WaitForCacheSync(ctx.Done(), c.synced...)
}

// managed is one namespace whose quota the controller handles.
type managed struct {
	namespace  string
	tenant     string
	quota      *corev1.ResourceQuota // from the cache, read only
	assigned   corev1.ResourceList
	adjustment corev1.ResourceList
}

// collect returns the core namespaces and subnamespaces with a quota that
// has the assigned annotation, sorted by namespace name.
func (c *Controller) collect() ([]managed, error) {
	req, err := labels.NewRequirement("edge-net.io/kind", selection.In, []string{"core", "sub"})
	if err != nil {
		return nil, err
	}
	namespaces, err := c.namespaces.List(labels.NewSelector().Add(*req))
	if err != nil {
		return nil, err
	}
	var out []managed
	for _, ns := range namespaces {
		kind := ns.GetLabels()["edge-net.io/kind"]
		rq, err := c.quotas.ResourceQuotas(ns.GetName()).Get(kind + "-quota")
		if err != nil {
			if !errors.IsNotFound(err) {
				klog.Warningf("%s: %v", ns.GetName(), err)
			}
			continue
		}
		if _, ok := rq.GetAnnotations()[overlay.AssignedAnnotation]; !ok {
			klog.V(2).Infof("%s: quota has no assigned annotation yet, skipped", ns.GetName())
			continue
		}
		assigned, err := overlay.Assigned(rq)
		if err != nil {
			klog.Warningf("%s: %v, skipped", ns.GetName(), err)
			continue
		}
		adjustment, err := overlay.Adjustment(rq)
		if err != nil {
			klog.Warningf("%s: %v, skipped", ns.GetName(), err)
			continue
		}
		tenant := ns.GetLabels()["edge-net.io/tenant"]
		if tenant == "" {
			tenant = ns.GetName()
		}
		out = append(out, managed{namespace: ns.GetName(), tenant: tenant, quota: rq, assigned: assigned, adjustment: adjustment})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].namespace < out[j].namespace })
	return out, nil
}

// demand returns the estimated demand of m for resource r: the usage from
// the quota status plus the pods its ReplicaSets and StatefulSets still
// want to create.
func (c *Controller) demand(m managed, r corev1.ResourceName) (int64, error) {
	var used int64
	if q, ok := m.quota.Status.Used[r]; ok {
		used = toInt(r, q)
	}
	rss, err := c.replicaSets.ReplicaSets(m.namespace).List(labels.Everything())
	if err != nil {
		return 0, err
	}
	stss, err := c.statefulSets.StatefulSets(m.namespace).List(labels.Everything())
	if err != nil {
		return 0, err
	}
	return used + missingAmount(r, rss, stss), nil
}

// Round runs one reallocation round.
func (c *Controller) Round(ctx context.Context) error {
	namespaces, err := c.collect()
	if err != nil {
		return err
	}
	targets := make(map[string]corev1.ResourceList, len(namespaces))
	for _, m := range namespaces {
		targets[m.namespace] = corev1.ResourceList{}
	}

	for _, r := range c.opt.Resources {
		var in []realloc.Namespace
		for _, m := range namespaces {
			q, ok := m.assigned[r]
			if !ok {
				continue
			}
			d, err := c.demand(m, r)
			if err != nil {
				return err
			}
			var delta int64
			if a, ok := m.adjustment[r]; ok {
				delta = toInt(r, a)
			}
			in = append(in, realloc.Namespace{Name: m.namespace, Tenant: m.tenant, Assigned: toInt(r, q), Demand: d, Adjustment: delta})
		}
		g := c.opt.Granularity[r]
		if g < 1 {
			g = 1
		}
		solverOpt := realloc.Options{
			HeadroomPermille: c.opt.HeadroomPermille,
			TenantFirst:      c.opt.TenantFirst,
			CrossTenant:      c.opt.CrossTenant,
			Granularity:      g,
			MinStep:          c.opt.MinStep[r],
		}
		var res realloc.Result
		switch c.opt.Algorithm {
		case "", "proportional":
			res, err = realloc.Solve(in, solverOpt)
		case "weighted":
			res, err = realloc.SolveWeighted(in, solverOpt)
		default:
			return fmt.Errorf("unknown algorithm %q", c.opt.Algorithm)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", r, err)
		}
		klog.Infof("round %s: surplus=%d need=%d matched=%d changed=%v", r, res.TotalSurplus, res.TotalNeed, res.Matched, res.Changed)
		for name, t := range res.Target {
			targets[name][r] = fromInt(r, t)
		}
	}
	return c.apply(ctx, namespaces, targets)
}

// Reset sets every adjustment to zero, decreases first. Run it before
// removing the controller, so that no adjustment stays on the quotas.
func (c *Controller) Reset(ctx context.Context) error {
	namespaces, err := c.collect()
	if err != nil {
		return err
	}
	targets := make(map[string]corev1.ResourceList, len(namespaces))
	for _, m := range namespaces {
		zero := corev1.ResourceList{}
		for _, r := range c.opt.Resources {
			zero[r] = fromInt(r, 0)
		}
		targets[m.namespace] = zero
	}
	evict := c.opt.Evict
	c.opt.Evict = false
	defer func() { c.opt.Evict = evict }()
	return c.apply(ctx, namespaces, targets)
}

// apply writes the target adjustments: first every decrease, then, if all
// decreases succeeded, every increase. A namespace whose adjustment goes
// down for one resource and up for another gets one write in each phase.
func (c *Controller) apply(ctx context.Context, namespaces []managed, targets map[string]corev1.ResourceList) error {
	type step struct {
		m   managed
		adj corev1.ResourceList
	}
	var decreases, increases []step
	for _, m := range namespaces {
		target := targets[m.namespace]
		mid := corev1.ResourceList{}
		down, up := false, false
		for _, r := range c.opt.Resources {
			t, ok := target[r]
			if !ok {
				continue
			}
			old := fromInt(r, 0)
			if a, ok := m.adjustment[r]; ok {
				old = a
			}
			switch t.Cmp(old) {
			case -1:
				down = true
				mid[r] = t
			case 1:
				up = true
				mid[r] = old
			default:
				mid[r] = old
			}
		}
		if down {
			decreases = append(decreases, step{m: m, adj: mid})
		}
		if up {
			increases = append(increases, step{m: m, adj: target})
		}
	}

	if c.opt.DryRun {
		for _, s := range append(decreases, increases...) {
			klog.Infof("dry-run: %s adjustment -> %v", s.m.namespace, s.adj)
		}
		return nil
	}

	for _, s := range decreases {
		if err := c.writeAdjustment(ctx, s.m, s.adj); err != nil {
			return fmt.Errorf("decrease %s: %w; increases skipped this round", s.m.namespace, err)
		}
	}
	if c.opt.Evict {
		for _, s := range decreases {
			c.evictOverQuota(ctx, s.m, s.adj)
		}
	}
	var firstErr error
	for _, s := range increases {
		if err := c.writeAdjustment(ctx, s.m, s.adj); err != nil {
			// Only this namespace misses its increase; the sum of hard
			// limits stays below the sum of assigned quotas.
			klog.Warningf("increase %s: %v", s.m.namespace, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if c.opt.Nudge {
			c.nudge(ctx, s.m.namespace)
		}
	}
	return firstErr
}

// writeAdjustment stores adj for the managed resources of m, keeps the
// adjustment of any other resource, and updates hard. It reads the object
// from the API server and retries on conflict, so that a concurrent change
// of the assigned quota by EdgeNet is not lost.
func (c *Controller) writeAdjustment(ctx context.Context, m managed, adj corev1.ResourceList) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		rq, err := c.kubeclientset.CoreV1().ResourceQuotas(m.namespace).Get(ctx, m.quota.GetName(), metav1.GetOptions{})
		if err != nil {
			return err
		}
		current, err := overlay.Adjustment(rq)
		if err != nil {
			return err
		}
		merged := current.DeepCopy()
		for r, q := range adj {
			if q.IsZero() {
				delete(merged, r)
			} else {
				merged[r] = q
			}
		}
		if err := overlay.SetAdjustment(rq, merged); err != nil {
			return err
		}
		if _, err = c.kubeclientset.CoreV1().ResourceQuotas(m.namespace).Update(ctx, rq, metav1.UpdateOptions{}); err != nil {
			return err
		}
		klog.Infof("quota write %s adjustment=%s", m.namespace, formatList(merged))
		return nil
	})
}

// evictOverQuota evicts pods of m if m was borrowing before this round and
// its new hard limit is below the requests of its active pods. Namespaces
// that were not borrowing are never evicted.
func (c *Controller) evictOverQuota(ctx context.Context, m managed, newAdj corev1.ResourceList) {
	wasBorrowing := false
	for _, r := range c.opt.Resources {
		if a, ok := m.adjustment[r]; ok && a.Sign() > 0 {
			wasBorrowing = true
		}
	}
	if !wasBorrowing {
		return
	}
	pods, err := c.pods.Pods(m.namespace).List(labels.Everything())
	if err != nil {
		klog.Warningf("%s: list pods: %v", m.namespace, err)
		return
	}
	hard := overlay.Hard(m.assigned, newAdj)
	for _, p := range selectEvictions(pods, hard, c.opt.Resources) {
		eviction := &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: p.GetName(), Namespace: p.GetNamespace()}}
		if err := c.kubeclientset.CoreV1().Pods(p.GetNamespace()).EvictV1(ctx, eviction); err != nil {
			klog.Warningf("evict %s/%s: %v", p.GetNamespace(), p.GetName(), err)
			continue
		}
		klog.Infof("evicted %s/%s (borrowed quota reclaimed)", p.GetNamespace(), p.GetName())
	}
}

// nudge annotates the ReplicaSets of namespace that still miss replicas.
// TODO: verify on a cluster that this triggers an immediate sync and that
// the Deployment controller keeps the annotation (TESTING_PLAN.md K13).
func (c *Controller) nudge(ctx context.Context, namespace string) {
	rss, err := c.replicaSets.ReplicaSets(namespace).List(labels.Everything())
	if err != nil {
		klog.Warningf("%s: list replicasets: %v", namespace, err)
		return
	}
	patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, NudgeAnnotation, c.now().UTC().Format(time.RFC3339Nano)))
	for _, rs := range rss {
		want := int32(1)
		if rs.Spec.Replicas != nil {
			want = *rs.Spec.Replicas
		}
		if want <= rs.Status.Replicas {
			continue
		}
		if _, err := c.kubeclientset.AppsV1().ReplicaSets(namespace).Patch(ctx, rs.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			klog.Warningf("nudge %s/%s: %v", namespace, rs.GetName(), err)
		}
	}
}

// formatList renders a ResourceList as "cpu=-32m;memory=-93Mi" (sorted, ";" so
// the value fits in one CSV field). An empty list is "-".
func formatList(l corev1.ResourceList) string {
	if len(l) == 0 {
		return "-"
	}
	names := make([]string, 0, len(l))
	for r := range l {
		names = append(names, string(r))
	}
	sort.Strings(names)
	out := ""
	for i, n := range names {
		q := l[corev1.ResourceName(n)]
		if i > 0 {
			out += ";"
		}
		out += n + "=" + q.String()
	}
	return out
}
