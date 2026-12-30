// SPDX-FileCopyrightText: 2020-2026 SAP SE or an SAP affiliate company and Gardenlinux contributors
// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0
//
// The rule for Node Feature Discovery is copied from helm/gpu-operator-values.yaml in
// github.com/gardenlinux/gardenlinux-nvidia-installer. Changed: written in Go. The rest is our own.

package gpuoperator

import (
	"cmp"
	"slices"

	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	"github.com/gardener/gardener/pkg/utils"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

// driverRepository holds the ready-made driver images for Garden Linux, one path per installer release.
const driverRepository = "ghcr.io/gardenlinux/gardenlinux-nvidia-installer/"

// osVersionLabel is a template of Node Feature Discovery. The operator puts the OS version from this label into the tag
// of the driver image, and the images for Garden Linux all end in "gardenlinux0".
const osVersionLabel = `{{ range .system.osrelease }}feature.node.kubernetes.io/system-os_release.VERSION_ID=0
{{ end }}
`

// values returns the chart values.
func values(cfg Config) map[string]any {
	// A GPU pool with an extra taint would otherwise get no driver, while the operator reports that it is ready.
	everyTaint := []corev1.Toleration{
		{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
		{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute},
	}
	systemNodes := map[string]any{v1beta1constants.LabelWorkerPoolSystemComponents: "true"}
	// Always set, even if empty. Otherwise the defaults of the chart apply.
	systemTolerations := sortedTolerations(cfg.SystemTolerations)

	return utils.MergeMaps(map[string]any{
		"psa": map[string]any{"enabled": true},
		"cdi": map[string]any{"enabled": true},
		"operator": map[string]any{
			// Both need Helm hooks, which the chart renderer leaves out.
			"upgradeCRD":   false,
			"cleanupCRD":   false,
			"nodeSelector": systemNodes,
			"tolerations":  systemTolerations,
		},
		"driver": map[string]any{
			"usePrecompiled": true,
			"version":        osversions.Driver(),
			"repository":     driverRepository + osversions.Installer(),
			// A driver pod can then start after a VM restart even if the registry doesn't answer.
			"imagePullPolicy": "IfNotPresent",
			// Only Gardener replaces nodes. The operator could leave them cordoned.
			"upgradePolicy": map[string]any{"autoUpgrade": false},
		},
		// Garden Linux mounts /usr read-only, so the chart's default can't work.
		"toolkit": map[string]any{"installDir": "/opt/nvidia"},
		// Splitting GPUs isn't offered, and the first target, the NVIDIA L4, can't do it.
		"migManager": map[string]any{"enabled": false},
		"daemonsets": map[string]any{
			// Without this, deleting a shoot deletes DaemonSets that the running operator creates again.
			"labels": map[string]any{v1beta1constants.ShootNoCleanup: "true"},
			// The driver has to stay until the GPU workloads have left a node that the autoscaler removes.
			"annotations": map[string]any{"cluster-autoscaler.kubernetes.io/enable-ds-eviction": "false"},
			"tolerations": everyTaint,
		},
		"node-feature-discovery": map[string]any{
			"master": map[string]any{"nodeSelector": systemNodes, "tolerations": systemTolerations},
			"gc":     map[string]any{"nodeSelector": systemNodes, "tolerations": systemTolerations},
			"worker": map[string]any{
				"tolerations": everyTaint,
				"config": map[string]any{"sources": map[string]any{"custom": []any{map[string]any{
					"name":           "gardenlinux-version",
					"labelsTemplate": osVersionLabel,
					"matchFeatures": []any{map[string]any{
						"feature":          "system.osrelease",
						"matchExpressions": map[string]any{"GARDENLINUX_VERSION": map[string]any{"op": "Exists"}},
					}},
				}}}},
			},
		},
	}, cfg.ExtraValues)
}

// sortedTolerations returns a sorted copy. Gardener's ExtractSystemComponentsTolerations sorts only by key, so
// tolerations with the same key can change places, and that would restart the pods.
func sortedTolerations(tolerations []corev1.Toleration) []corev1.Toleration {
	sorted := slices.Clone(tolerations)
	slices.SortFunc(sorted, func(a, b corev1.Toleration) int {
		return cmp.Or(
			cmp.Compare(a.Key, b.Key),
			cmp.Compare(a.Operator, b.Operator),
			cmp.Compare(a.Value, b.Value),
			cmp.Compare(a.Effect, b.Effect),
			cmp.Compare(ptr.Deref(a.TolerationSeconds, 0), ptr.Deref(b.TolerationSeconds, 0)),
		)
	})
	return sorted
}
