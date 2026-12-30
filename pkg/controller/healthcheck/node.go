// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package healthcheck reports problems with the GPUs of a shoot in the status of its Extension resource. From there,
// gardenlet copies them to the Shoot.
package healthcheck

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	"github.com/gardener/gardener/extensions/pkg/controller/healthcheck"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/utils/kubernetes/health"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/utils/clock"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/foreign"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpupool"
)

const (
	// neverExpires is the threshold of every Progressing result. The library has one timer per condition, starts it again
	// after every error, and would turn Progressing into False without a threshold. Our checks have their own timers instead.
	neverExpires = 10 * 365 * 24 * time.Hour
	// maxNamedNodes limits the length of a message.
	maxNamedNodes = 5
	// maxTextLength limits the length of a text from the shoot, in bytes.
	maxTextLength = 500
	// nodeTerminating is the condition that the machine-controller-manager sets before it deletes a machine.
	nodeTerminating corev1.NodeConditionType = "Terminating"
)

// nodeCheck looks for nodes that don't offer all their GPUs. The library registers one check for all shoots. For every
// run it makes a shallow copy and sets the clients in it, so what has to outlive a run must be behind a pointer.
type nodeCheck struct {
	deadline time.Duration
	clock    clock.PassiveClock
	tracker  *tracker
	// unknown has the nodes whose machine type is unknown, so that each one is logged only once.
	unknown *tracker

	seed, shoot client.Client
}

var (
	_ healthcheck.SourceClient = (*nodeCheck)(nil)
	_ healthcheck.TargetClient = (*nodeCheck)(nil)
)

// NewNodeCheck returns a check that fails if a node in a supported GPU pool is ready but doesn't offer all its GPUs
// within the deadline. The check keeps the times in memory, so they start again when the extension restarts.
func NewNodeCheck(deadline time.Duration, clock clock.PassiveClock) healthcheck.HealthCheck {
	return &nodeCheck{deadline: deadline, clock: clock, tracker: newTracker(), unknown: newTracker()}
}

// InjectSourceClient sets the client for the seed.
func (c *nodeCheck) InjectSourceClient(seed client.Client) { c.seed = seed }

// InjectTargetClient sets the client for the shoot.
func (c *nodeCheck) InjectTargetClient(shoot client.Client) { c.shoot = shoot }

// SetLoggerSuffix does nothing. The library logs the results of this check, and puts its errors into the condition.
func (c *nodeCheck) SetLoggerSuffix(string, string) {}

// brokenNode is a node that doesn't offer all its GPUs.
type brokenNode struct {
	name, pool        string
	uid               types.UID
	ready             bool
	offered, expected int64
}

// Check judges the nodes of the shoot whose control plane is in the namespace of the request.
func (c *nodeCheck) Check(ctx context.Context, request types.NamespacedName) (*healthcheck.SingleCheckResult, error) {
	healthy := &healthcheck.SingleCheckResult{Status: gardencorev1beta1.ConditionTrue}

	cluster, pools, err := findPools(ctx, c.seed, request.Namespace)
	if err != nil {
		return nil, err
	}
	if len(pools.Supported) == 0 {
		c.tracker.forget(request.Namespace)
		return healthy, nil
	}

	gpuNodes, err := listNodes(ctx, c.shoot, selection.In, pools.Supported)
	if err != nil {
		return nil, err
	}
	// Gardener keeps these failed nodes on purpose, for example to examine them.
	gpuNodes = slices.DeleteFunc(gpuNodes, health.IsNodePreservedAndUnhealthy)
	now := c.clock.Now()
	broken, unknown := findBroken(cluster, pools.Supported, gpuNodes)
	c.logUnknown(ctx, request.Namespace, now, unknown)
	// Before anything else that can fail, so that errors don't move the deadline.
	since := c.tracker.update(request.Namespace, now, readiness(broken))
	if len(broken) == 0 {
		return healthy, nil
	}

	if theirs, err := c.isForeign(ctx, request.Namespace); err != nil {
		return nil, err
	} else if theirs {
		// These nodes aren't ours to judge. If we install the operator later, they get the full time.
		c.tracker.forget(request.Namespace)
		return healthy, nil
	}

	// gardenlet reports nodes that aren't ready, but only if no extension reports a problem. So don't hide its message. The
	// nodes that Gardener keeps on purpose don't matter, because gardenlet reports other problems before those, too.
	if !allReady(gpuNodes) {
		return healthy, nil
	}
	otherNodes, err := listNodes(ctx, c.shoot, selection.NotIn, pools.Supported)
	if err != nil {
		return nil, err
	}
	if !allReady(slices.DeleteFunc(otherNodes, health.IsNodePreservedAndUnhealthy)) {
		return healthy, nil
	}

	// All nodes are ready here, so the tracker has a time for every broken one.
	overdue := slices.DeleteFunc(slices.Clone(broken), func(n brokenNode) bool { return now.Sub(since[n.uid]) < c.deadline })
	if len(overdue) == 0 {
		return &healthcheck.SingleCheckResult{
			Status: gardencorev1beta1.ConditionProgressing,
			Detail: fmt.Sprintf("Waiting up to %s until all GPUs are available. ", duration.HumanDuration(c.deadline)) +
				describe(broken, func(brokenNode) string { return "" }),
			ProgressingThreshold: ptr.To(neverExpires),
		}, nil
	}

	pods, err := c.driverPods(ctx)
	if err != nil {
		return nil, err
	}
	return &healthcheck.SingleCheckResult{
		Status: gardencorev1beta1.ConditionFalse,
		Detail: fmt.Sprintf("Not all GPUs were available within %s. ", duration.HumanDuration(c.deadline)) +
			describe(overdue, func(n brokenNode) string { return " " + likelyReason(pods[n.name]) }),
	}, nil
}

// findPools reads the Cluster from the seed and finds its GPU pools.
func findPools(ctx context.Context, seed client.Client, namespace string) (*extensionscontroller.Cluster, gpupool.Result, error) {
	cluster, err := extensionscontroller.GetCluster(ctx, seed, namespace)
	if err != nil {
		return nil, gpupool.Result{}, fmt.Errorf("can't read the Cluster %s: %w", namespace, err)
	}
	pools, err := gpupool.Detect(cluster)
	if err != nil {
		return nil, gpupool.Result{}, fmt.Errorf("can't look for GPU pools: %w", err)
	}
	return cluster, pools, nil
}

// listNodes lists the nodes that are in these pools (selection.In) or all others (selection.NotIn).
func listNodes(ctx context.Context, shoot client.Client, operator selection.Operator, pools []gpupool.Pool) ([]corev1.Node, error) {
	var names []string
	for _, pool := range pools {
		names = append(names, pool.Name)
	}
	requirement, err := labels.NewRequirement(v1beta1constants.LabelWorkerPool, operator, names)
	if err != nil {
		return nil, fmt.Errorf("can't select nodes by worker pool: %w", err)
	}

	nodes := &corev1.NodeList{}
	if err := shoot.List(ctx, nodes, client.MatchingLabelsSelector{Selector: labels.NewSelector().Add(*requirement)}); err != nil {
		return nil, fmt.Errorf("can't list the nodes of the shoot: %w", err)
	}
	return nodes.Items, nil
}

// findManagedResource returns our ManagedResource, or nil if we haven't installed the operator. If it exists, its objects
// may still be missing in the shoot.
func findManagedResource(ctx context.Context, seed client.Client, namespace string) (*resourcesv1alpha1.ManagedResource, error) {
	managedResource := &resourcesv1alpha1.ManagedResource{}
	err := seed.Get(ctx, client.ObjectKey{Namespace: namespace, Name: constants.ManagedResourceName}, managedResource)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("can't read the ManagedResource %s: %w", constants.ManagedResourceName, err)
	}
	return managedResource, nil
}

// isForeign tells whether the shoot has the GPU Operator of somebody else and not ours.
func (c *nodeCheck) isForeign(ctx context.Context, namespace string) (bool, error) {
	managedResource, err := findManagedResource(ctx, c.seed, namespace)
	if err != nil || managedResource != nil {
		return false, err
	}
	found, err := foreign.Find(ctx, c.shoot, namespace, false)
	if err != nil {
		return false, fmt.Errorf("can't look for another GPU Operator: %w", err)
	}
	return len(found) > 0, nil
}

// logUnknown logs the nodes that this check skips because the CloudProfile doesn't have their machine type. It writes one
// line at most, because the user of the shoot can create any number of Node objects.
func (c *nodeCheck) logUnknown(ctx context.Context, shoot string, now time.Time, nodes []corev1.Node) {
	current := map[types.UID]bool{}
	for _, node := range nodes {
		current[node.UID] = true
	}
	since := c.unknown.update(shoot, now, current)
	var added []string
	for _, node := range nodes {
		// An earlier time means that an earlier run has logged the node.
		if since[node.UID].Equal(now) {
			added = append(added, fmt.Sprintf("%s (machine type %s, worker pool %s)",
				node.Name, node.Labels[corev1.LabelInstanceTypeStable], node.Labels[v1beta1constants.LabelWorkerPool]))
		}
	}
	if len(added) > 0 {
		logf.FromContext(ctx).Info("Not checking the GPUs of some nodes, because the CloudProfile doesn't have their machine types",
			"count", len(added), "nodes", added[:min(len(added), maxNamedNodes)])
	}
}

// driverPods returns the driver pods by the name of their node.
func (c *nodeCheck) driverPods(ctx context.Context) (map[string]*corev1.Pod, error) {
	pods := &corev1.PodList{}
	if err := c.shoot.List(ctx, pods, client.InNamespace(constants.OperatorNamespace), client.MatchingLabels{"app.kubernetes.io/component": "nvidia-driver"}); err != nil {
		return nil, fmt.Errorf("can't list the driver pods of the shoot: %w", err)
	}
	byNode := map[string]*corev1.Pod{}
	for i := range pods.Items {
		byNode[nodeOf(&pods.Items[i])] = &pods.Items[i]
	}
	return byNode, nil
}

// nodeOf returns the name of the node that a pod of a DaemonSet is for, or nothing. As long as the pod isn't scheduled,
// only the affinity that the DaemonSet controller sets has the name.
func nodeOf(pod *corev1.Pod) string {
	if pod.Spec.NodeName != "" {
		return pod.Spec.NodeName
	}
	affinity := pod.Spec.Affinity
	if affinity == nil || affinity.NodeAffinity == nil || affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	for _, term := range affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, field := range term.MatchFields {
			if field.Key == metav1.ObjectNameField && field.Operator == corev1.NodeSelectorOpIn && len(field.Values) == 1 {
				return field.Values[0]
			}
		}
	}
	return ""
}

// findBroken returns the nodes that don't offer all GPUs of their machine type, sorted by name. It compares with the
// machine type and not with the capacity, because that only counts the GPUs that the device plugin found. The nodes
// whose machine type isn't in the CloudProfile are returned separately, because it can't judge them.
func findBroken(cluster *extensionscontroller.Cluster, pools []gpupool.Pool, nodes []corev1.Node) (broken []brokenNode, unknown []corev1.Node) {
	machineTypes := map[string]string{}
	for _, pool := range pools {
		machineTypes[pool.Name] = pool.MachineType
	}

	for _, node := range nodes {
		if node.DeletionTimestamp != nil || hasCondition(node, nodeTerminating) {
			continue
		}
		pool := node.Labels[v1beta1constants.LabelWorkerPool]
		offered, expected, known := countGPUs(cluster, node, machineTypes[pool])
		if !known {
			unknown = append(unknown, node)
			continue
		}
		if offered >= expected {
			continue
		}
		broken = append(broken, brokenNode{
			name:     node.Name,
			pool:     pool,
			uid:      node.UID,
			ready:    hasCondition(node, corev1.NodeReady),
			offered:  offered,
			expected: expected,
		})
	}
	// A client with a cache returns the nodes in any order, and a changed message would update the condition.
	slices.SortFunc(broken, func(a, b brokenNode) int { return cmp.Compare(a.name, b.name) })
	return broken, unknown
}

// countGPUs returns how many GPUs a node offers and how many its machine type has. known is false if the CloudProfile
// doesn't have the type.
func countGPUs(cluster *extensionscontroller.Cluster, node corev1.Node, poolMachineType string) (offered, expected int64, known bool) {
	// While a pool changes its machine type, its old nodes still have the previous one.
	expected, known = gpupool.MachineTypeGPUs(cluster, cmp.Or(node.Labels[corev1.LabelInstanceTypeStable], poolMachineType))
	allocatable := node.Status.Allocatable[constants.GPUResource]
	return allocatable.Value(), expected, known
}

func readiness(nodes []brokenNode) map[types.UID]bool {
	ready := map[types.UID]bool{}
	for _, node := range nodes {
		ready[node.uid] = node.ready
	}
	return ready
}

func allReady(nodes []corev1.Node) bool {
	return !slices.ContainsFunc(nodes, func(node corev1.Node) bool { return !hasCondition(node, corev1.NodeReady) })
}

func hasCondition(node corev1.Node, conditionType corev1.NodeConditionType) bool {
	return slices.ContainsFunc(node.Status.Conditions, func(condition corev1.NodeCondition) bool {
		return condition.Type == conditionType && condition.Status == corev1.ConditionTrue
	})
}

// describe names the nodes, each followed by its suffix.
func describe(nodes []brokenNode, suffix func(brokenNode) string) string {
	var sentences []string
	if len(nodes) > maxNamedNodes {
		sentences = append(sentences, fmt.Sprintf("This affects %d nodes, here are %d of them.", len(nodes), maxNamedNodes))
	}
	for _, node := range nodes[:min(len(nodes), maxNamedNodes)] {
		sentences = append(sentences, fmt.Sprintf("Node %s in worker pool %s offers %d of %d GPUs.", node.name, node.pool, node.offered, node.expected)+suffix(node))
	}
	return strings.Join(sentences, " ")
}

// likelyReason explains to the owner of the shoot why a node may not offer its GPUs. The pod is nil if there is none.
func likelyReason(driver *corev1.Pod) string {
	if driver == nil {
		return "It has no driver pod. Either the GPU Operator isn't installed, see the condition SystemComponentsHealthy, or it hasn't recognised the node as a GPU node."
	}
	if driver.Spec.NodeName == "" {
		reason := fmt.Sprintf("Its driver pod %s/%s can't be scheduled", driver.Namespace, driver.Name)
		for _, condition := range driver.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Message != "" {
				reason += ": " + strings.TrimSuffix(shorten(condition.Message), ".")
			}
		}
		return reason + "."
	}
	// The init containers come first, because the others wait for them.
	for i, container := range slices.Concat(driver.Status.InitContainerStatuses, driver.Status.ContainerStatuses) {
		waiting, running, terminated := container.State.Waiting, container.State.Running, container.State.Terminated
		if isInit := i < len(driver.Status.InitContainerStatuses); isInit && (running != nil || terminated != nil && terminated.ExitCode != 0) {
			return fmt.Sprintf("The init container %s of its driver pod hasn't finished.", container.Name)
		}
		// PodInitializing only means that it waits for the init containers.
		if waiting == nil || waiting.Reason == "PodInitializing" {
			continue
		}
		if waiting.Reason == "ImagePullBackOff" || waiting.Reason == "ErrImagePull" {
			return fmt.Sprintf("The image %s of its driver pod can't be pulled (%s).", container.Image, waiting.Reason)
		}
		return fmt.Sprintf("The container %s of its driver pod doesn't start (%s).", container.Name, waiting.Reason)
	}
	if !slices.ContainsFunc(driver.Status.Conditions, func(condition corev1.PodCondition) bool {
		return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
	}) {
		return fmt.Sprintf("Its driver pod %s/%s isn't ready.", driver.Namespace, driver.Name)
	}
	return fmt.Sprintf("Its driver runs, so a GPU may have failed, or there is a problem with the container toolkit or the device plugin in the namespace %s.", constants.OperatorNamespace)
}

// shorten cuts a long text. The user of the shoot can write what the operator or the scheduler reports, and the text ends
// up in the Extension and in the Shoot.
func shorten(text string) string {
	if len(text) <= maxTextLength {
		return text
	}
	// This drops the rest of a character that was cut.
	return strings.ToValidUTF8(text[:maxTextLength], "") + "…"
}
