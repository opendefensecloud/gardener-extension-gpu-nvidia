// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package gpuoperator_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestGPUOperator(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GPU Operator Suite")
}
