// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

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
	v1beta1helper "github.com/gardener/gardener/pkg/api/core/v1beta1/helper"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/foreign"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpupool"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	// clusterPolicyName is the name of our ClusterPolicy, which holds the operator's settings and status.
	clusterPolicyName = "cluster-policy"
	// reasonReconcileFailed is the reason in the status of a ClusterPolicy when the operator is stuck.
	reasonReconcileFailed = "ReconcileFailed"
	// maxNamedObjects limits the length of a message. A complete installation has fewer objects that count.
	maxNamedObjects = 20
)

var clusterPolicyKind = schema.GroupVersionKind{Group: "nvidia.com", Version: "v1", Kind: "ClusterPolicy"}

// installationCheck looks for worker pools that can't get a driver, and for problems with the GPU Operator itself.
type installationCheck struct {
	deadline time.Duration

	seed, shoot client.Client
}

var (
	_ healthcheck.SourceClient = (*installationCheck)(nil)
	_ healthcheck.TargetClient = (*installationCheck)(nil)
)

// NewInstallationCheck returns a check that fails if the GPU Operator can't serve all GPU pools. What may still resolve
// itself is only reported as a failure after the deadline.
func NewInstallationCheck(deadline time.Duration) healthcheck.HealthCheck {
	return &installationCheck{deadline: deadline}
}

// InjectSourceClient sets the client for the seed.
func (c *installationCheck) InjectSourceClient(seed client.Client) { c.seed = seed }

// InjectTargetClient sets the client for the shoot.
func (c *installationCheck) InjectTargetClient(shoot client.Client) { c.shoot = shoot }

// SetLoggerSuffix does nothing. The library logs the results of this check, and puts its errors into the condition.
func (c *installationCheck) SetLoggerSuffix(string, string) {}

// Check judges the shoot whose control plane is in the namespace of the request.
func (c *installationCheck) Check(ctx context.Context, request types.NamespacedName) (*healthcheck.SingleCheckResult, error) {
	cluster, pools, err := findPools(ctx, c.seed, request.Namespace)
	if err != nil {
		return nil, err
	}
	managedResource, err := findManagedResource(ctx, c.seed, request.Namespace)
	if err != nil {
		return nil, err
	}
	installed := managedResource != nil
	if !installed && len(pools.Supported) == 0 && len(pools.Unsupported) == 0 {
		return &healthcheck.SingleCheckResult{Status: gardencorev1beta1.ConditionTrue}, nil
	}

	others, err := foreign.Find(ctx, c.shoot, request.Namespace, installed)
	if err != nil {
		return nil, fmt.Errorf("can't look for another GPU Operator: %w", err)
	}
	if len(others) > 0 && !installed {
		return &healthcheck.SingleCheckResult{
			Status: gardencorev1beta1.ConditionFalse,
			Detail: fmt.Sprintf("The GPU Operator isn't installed, because the shoot has objects of another GPU Operator or of Node Feature Discovery: %s. "+
				"Remove them, or remove the extension %s from the Shoot to keep them.", enumerate(others), constants.ExtensionType),
		}, nil
	}

	// Waiting doesn't help against these.
	var failures []string
	if len(others) > 0 {
		failures = append(failures, fmt.Sprintf("The shoot has objects that conflict with its GPU Operator: %s. Remove them.", enumerate(others)))
	}
	if len(pools.Unsupported) > 0 {
		failures = append(failures, describeUnsupported(pools))
	}
	withoutDriver, err := c.findPoolsWithoutDriver(ctx, cluster, pools.Supported)
	if err != nil {
		return nil, err
	}
	if len(withoutDriver) > 0 {
		failures = append(failures, fmt.Sprintf("This version of the extension knows no driver for the Garden Linux version of these worker pools: %s. It knows drivers for %s.",
			describePools(withoutDriver, func(pool gpupool.Pool) string { return cmp.Or(pool.ImageVersion, "unknown") }), strings.Join(osversions.Supported(), ", ")))
	}

	var waitingFor string
	switch {
	case !installed && len(pools.Supported) > 0:
		waitingFor = "The GPU Operator isn't installed yet. The next reconciliation of the Shoot installs it. If that has failed, the last errors of the Shoot say why."
	// Without a supported or unknown pool, the operator is being removed. gardenlet reports it if that gets stuck.
	case installed && (len(pools.Supported) > 0 || len(pools.Unknown) > 0):
		if waitingFor, err = c.checkClusterPolicy(ctx); err != nil {
			return nil, err
		}
	}

	details := failures
	if waitingFor != "" {
		details = append(details, waitingFor)
	}
	if len(details) == 0 {
		return &healthcheck.SingleCheckResult{Status: gardencorev1beta1.ConditionTrue}, nil
	}
	if installed {
		// gardenlet doesn't look at the ManagedResource while we report something, so it can't name this error.
		if message := applyError(managedResource); message != "" {
			details = append(details, "Gardener's resource manager reports an error: "+message)
		}
	}
	detail := strings.Join(details, " ")
	if len(failures) == 0 {
		return &healthcheck.SingleCheckResult{
			Status:               gardencorev1beta1.ConditionProgressing,
			Detail:               detail,
			ProgressingThreshold: ptr.To(c.deadline),
		}, nil
	}
	return &healthcheck.SingleCheckResult{Status: gardencorev1beta1.ConditionFalse, Detail: detail}, nil
}

// findPoolsWithoutDriver returns the pools whose Garden Linux version isn't in our list. It leaves out a pool if one of
// its nodes runs this version and offers all its GPUs, because that proves that there is a driver.
func (c *installationCheck) findPoolsWithoutDriver(ctx context.Context, cluster *extensionscontroller.Cluster, pools []gpupool.Pool) ([]gpupool.Pool, error) {
	unlisted := slices.DeleteFunc(slices.Clone(pools), func(pool gpupool.Pool) bool { return osversions.Listed(pool.ImageVersion) })
	if len(unlisted) == 0 {
		return nil, nil
	}
	nodes, err := listNodes(ctx, c.shoot, selection.In, unlisted)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(unlisted, func(pool gpupool.Pool) bool {
		return slices.ContainsFunc(nodes, func(node corev1.Node) bool {
			if node.Labels[v1beta1constants.LabelWorkerPool] != pool.Name || !runsVersion(node, pool.ImageVersion) {
				return false
			}
			offered, expected, _ := countGPUs(cluster, node, pool.MachineType)
			// A node without GPUs has no driver, so it proves nothing.
			return expected > 0 && offered >= expected
		})
	}), nil
}

// runsVersion tells whether the node runs this version of Garden Linux. Its osImage is "Garden Linux 2150.19.0".
func runsVersion(node corev1.Node, version string) bool {
	return slices.Contains(strings.Fields(node.Status.NodeInfo.OSImage), version)
}

// checkClusterPolicy returns what keeps the operator from working, or nothing.
//
// It ignores the reason OperandNotReady. The operator reports that after every update of its chart until all GPU nodes
// have been replaced, although they work. The node check finds those that don't.
func (c *installationCheck) checkClusterPolicy(ctx context.Context) (string, error) {
	object := &unstructured.Unstructured{}
	object.SetGroupVersionKind(clusterPolicyKind)
	err := c.shoot.Get(ctx, client.ObjectKey{Name: clusterPolicyName}, object)
	// There is no match for the kind until the resource manager has created the CRD.
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return fmt.Sprintf("The GPU Operator can't work yet, because the shoot has no ClusterPolicy %s.", clusterPolicyName), nil
	}
	if err != nil {
		return "", fmt.Errorf("can't read the ClusterPolicy %s of the shoot: %w", clusterPolicyName, err)
	}

	var policy struct {
		Status struct {
			State      string             `json:"state"`
			Conditions []metav1.Condition `json:"conditions"`
		} `json:"status"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &policy); err != nil {
		return "", fmt.Errorf("can't read the status of the ClusterPolicy %s: %w", clusterPolicyName, err)
	}
	for _, condition := range policy.Status.Conditions {
		if condition.Reason == reasonReconcileFailed {
			return "The GPU Operator reports an error: " + condition.Message, nil
		}
	}
	if policy.Status.State == "" {
		return fmt.Sprintf("The GPU Operator hasn't processed its ClusterPolicy yet. Its pod may not be running in the namespace %s.", constants.OperatorNamespace), nil
	}
	return "", nil
}

// applyError returns why the resource manager couldn't apply our objects, or nothing.
func applyError(managedResource *resourcesv1alpha1.ManagedResource) string {
	applied := v1beta1helper.GetCondition(managedResource.Status.Conditions, resourcesv1alpha1.ResourcesApplied)
	if applied == nil {
		return ""
	}
	// While it tries again, the status is Progressing, but the reason and the message are still those of the failure.
	if applied.Status == gardencorev1beta1.ConditionFalse || applied.Reason == resourcesv1alpha1.ConditionApplyFailed {
		return applied.Message
	}
	return ""
}

// describeUnsupported names the unsupported pools, and warns if there are supported ones, too.
func describeUnsupported(pools gpupool.Result) string {
	message := fmt.Sprintf("GPU nodes need Garden Linux on amd64, so these worker pools can't use their GPUs: %s.",
		describePools(pools.Unsupported, func(pool gpupool.Pool) string {
			return cmp.Or(pool.Image, "unknown") + " on " + pool.Architecture
		}))
	if len(pools.Supported) > 0 {
		message += " Don't mix them with GPU pools that are supported, because the GPU Operator reads the operating system from one node and uses it for all."
	}
	return message
}

// describePools names the pools, each followed by a detail in brackets.
func describePools(pools []gpupool.Pool, detail func(gpupool.Pool) string) string {
	var names []string
	for _, pool := range pools {
		names = append(names, fmt.Sprintf("%s (%s)", pool.Name, detail(pool)))
	}
	return strings.Join(names, ", ")
}

// enumerate joins the names of objects, but not all if there are too many.
func enumerate(names []string) string {
	if len(names) > maxNamedObjects {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamedObjects], ", "), len(names)-maxNamedObjects)
	}
	return strings.Join(names, ", ")
}
