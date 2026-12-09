package main

import (
	"context"
	"flag"
	"log"
	"os"
	"strings"
	"time"

	"github.com/EdgeNet-project/edgenet/pkg/bootstrap"
	"github.com/EdgeNet-project/edgenet/pkg/controller/core/v1alpha1/quotareallocation"
	"github.com/EdgeNet-project/edgenet/pkg/signals"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	kubeinformers "k8s.io/client-go/informers"
	"k8s.io/klog"
)

func main() {
	klog.InitFlags(nil)
	flag.String("kubeconfig-path", bootstrap.GetDefaultKubeconfigPath(), "Path to the kubeconfig file's directory")
	interval := flag.Duration("interval", 5*time.Second, "Time between two reallocation rounds")
	algorithm := flag.String("algorithm", "proportional", "Reallocation algorithm: proportional (need-proportional matching) or weighted (Koordinator runtime quota)")
	resources := flag.String("resources", "cpu,memory", "Comma-separated quota resources to reallocate")
	headroom := flag.Float64("headroom", 0, "Fraction of its assigned quota that a lender keeps above its demand, in [0, 1]")
	tenantFirst := flag.Bool("tenant-first", true, "Match lenders and borrowers inside each tenant first")
	crossTenant := flag.Bool("cross-tenant", true, "Allow quota to be lent between tenants")
	evict := flag.Bool("evict", true, "Evict pods of a former borrower whose hard limit drops below its usage")
	nudge := flag.Bool("nudge", true, "Annotate ReplicaSets of namespaces whose hard limit went up")
	granularityCPU := flag.String("granularity-cpu", "10m", "Smallest CPU step that is lent")
	granularityMemory := flag.String("granularity-memory", "1Mi", "Smallest memory step that is lent")
	minStepCPU := flag.String("min-step-cpu", "0", "Ignore CPU target changes smaller than this")
	minStepMemory := flag.String("min-step-memory", "0", "Ignore memory target changes smaller than this")
	qps := flag.Float64("kube-api-qps", 5, "Client-side rate limit for API requests (client-go default 5)")
	burst := flag.Int("kube-api-burst", 10, "Client-side burst for API requests (client-go default 10)")
	dryRun := flag.Bool("dry-run", false, "Compute and log every round, write nothing")
	reset := flag.Bool("reset", false, "Set every adjustment to 0 and exit")
	flag.Parse()

	if *headroom < 0 || *headroom > 1 {
		klog.Fatalf("--headroom must be in [0, 1], got %v", *headroom)
	}
	opt := quotareallocation.Options{
		Interval:         *interval,
		Algorithm:        *algorithm,
		HeadroomPermille: int64(*headroom*1000 + 0.5),
		TenantFirst:      *tenantFirst,
		CrossTenant:      *crossTenant,
		Evict:            *evict,
		Nudge:            *nudge,
		DryRun:           *dryRun,
		Granularity:      map[corev1.ResourceName]int64{},
		MinStep:          map[corev1.ResourceName]int64{},
	}
	for _, r := range strings.Split(*resources, ",") {
		if r = strings.TrimSpace(r); r != "" {
			opt.Resources = append(opt.Resources, corev1.ResourceName(r))
		}
	}
	// CPU amounts are in millicores, memory in bytes (see quotareallocation.toInt).
	gCPU, sCPU := parse("granularity-cpu", *granularityCPU), parse("min-step-cpu", *minStepCPU)
	gMem, sMem := parse("granularity-memory", *granularityMemory), parse("min-step-memory", *minStepMemory)
	for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceRequestsCPU} {
		opt.Granularity[r], opt.MinStep[r] = gCPU.MilliValue(), sCPU.MilliValue()
	}
	for _, r := range []corev1.ResourceName{corev1.ResourceMemory, corev1.ResourceRequestsMemory} {
		opt.Granularity[r], opt.MinStep[r] = gMem.Value(), sMem.Value()
	}

	stopCh := signals.SetupSignalHandler()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-stopCh
		cancel()
	}()

	var authentication string
	if authentication = strings.TrimSpace(os.Getenv("AUTHENTICATION_STRATEGY")); authentication != "kubeconfig" {
		authentication = "serviceaccount"
	}
	config, err := bootstrap.GetRestConfig(authentication)
	if err != nil {
		log.Println(err.Error())
		panic(err.Error())
	}
	// Each quota write is a Get and an Update; at the client-go defaults a round
	// that writes n quotas takes about 0.4 s * n.
	config.QPS, config.Burst = float32(*qps), *burst
	kubeclientset, err := bootstrap.CreateKubeClientset(config)
	if err != nil {
		log.Println(err.Error())
		panic(err.Error())
	}

	kubeInformerFactory := kubeinformers.NewSharedInformerFactory(kubeclientset, time.Second*30)
	controller := quotareallocation.NewController(kubeclientset, kubeInformerFactory, opt)
	kubeInformerFactory.Start(stopCh)

	if *reset {
		if !controller.WaitForCacheSync(ctx) {
			klog.Fatal("failed to wait for caches to sync")
		}
		if err := controller.Reset(ctx); err != nil {
			klog.Fatalf("reset failed: %v", err)
		}
		klog.Info("all adjustments set to 0")
		return
	}
	if err := controller.Run(ctx); err != nil {
		klog.Fatalf("Error running controller: %s", err.Error())
	}
}

func parse(flagName, value string) resource.Quantity {
	q, err := resource.ParseQuantity(value)
	if err != nil {
		klog.Fatalf("--%s: %v", flagName, err)
	}
	return q
}
