// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package foreign_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/foreign"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
)

const (
	controlPlaneNamespace = "shoot--a--b"
	ourOrigin             = "shoot--a--b/extension-gpu-nvidia"
)

// object returns an object, changed by the mutators. Without origin, it has no origin annotation.
func object(apiVersion, kind, namespace, name string, mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	o := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: apiVersion, Kind: kind},
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
	}
	for _, mutate := range mutators {
		mutate(o)
	}
	return o
}

func origin(value string) func(*metav1.PartialObjectMetadata) {
	return func(o *metav1.PartialObjectMetadata) {
		metav1.SetMetaDataAnnotation(&o.ObjectMeta, "resources.gardener.cloud/origin", value)
	}
}

func label(key, value string) func(*metav1.PartialObjectMetadata) {
	return func(o *metav1.PartialObjectMetadata) { metav1.SetMetaDataLabel(&o.ObjectMeta, key, value) }
}

func clusterPolicy(name string, mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	return object("nvidia.com/v1", "ClusterPolicy", "", name, mutators...)
}

func gpuCluster(name string, mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	return object("nvidia.com/v1alpha1", "GPUCluster", "", name, mutators...)
}

func deployment(namespace, name string, mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	return object("apps/v1", "Deployment", namespace, name, mutators...)
}

func operatorNamespace(mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	return object("v1", "Namespace", "", "gpu-operator", mutators...)
}

func crd(name string, mutators ...func(*metav1.PartialObjectMetadata)) client.Object {
	return object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", name, mutators...)
}

// crds returns the CRDs that we install.
func crds(mutators ...func(*metav1.PartialObjectMetadata)) []client.Object {
	var objects []client.Object
	for _, name := range gpuoperator.CRDNames() {
		objects = append(objects, crd(name, mutators...))
	}
	return objects
}

var (
	isOperator = label("app.kubernetes.io/component", "gpu-operator")
	isNFD      = label("app.kubernetes.io/name", "node-feature-discovery")
)

// shootWith returns a client whose scheme knows no kind. If fail returns an error for the kind of a request, the request
// fails with it.
func shootWith(fail func(kind string) error, objects ...client.Object) client.Client {
	return fake.NewClientBuilder().
		WithScheme(runtime.NewScheme()).
		WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
				if err := fail(o.GetObjectKind().GroupVersionKind().Kind); err != nil {
					return err
				}
				return c.Get(ctx, key, o, opts...)
			},
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if err := fail(list.GetObjectKind().GroupVersionKind().Kind); err != nil {
					return err
				}
				if err := c.List(ctx, list, opts...); err != nil {
					return err
				}
				// An API server doesn't tell the real kind of the items, but the fake client does.
				metadata, ok := list.(*metav1.PartialObjectMetadataList)
				Expect(ok).To(BeTrue(), "only metadata should be read, not %T", list)
				for i := range metadata.Items {
					metadata.Items[i].TypeMeta = metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadata"}
				}
				return nil
			},
		}).
		Build()
}

func neverFail(string) error { return nil }

// failFor returns err for requests for this kind or a list of it.
func failFor(kind string, err error) func(string) error {
	return func(requested string) error {
		if requested == kind || requested == kind+"List" {
			return err
		}
		return nil
	}
}

var _ = Describe("Find", func() {
	DescribeTable("before the installation",
		func(ctx SpecContext, objects []client.Object, expected ...string) {
			Expect(foreign.Find(ctx, shootWith(neverFail, objects...), controlPlaneNamespace, false)).To(HaveExactElements(expected))
		},
		Entry("our CRDs from an earlier installation", crds(origin(ourOrigin))),
		Entry("our CRDs from before a control plane migration", crds(origin("some-cluster-id:"+ourOrigin))),
		Entry("a CRD without origin",
			[]client.Object{crd("clusterpolicies.nvidia.com")},
			"CustomResourceDefinition clusterpolicies.nvidia.com"),
		Entry("all CRDs without origin",
			crds(),
			"CustomResourceDefinition clusterpolicies.nvidia.com",
			"CustomResourceDefinition computedomaincliques.resource.nvidia.com",
			"CustomResourceDefinition computedomains.resource.nvidia.com",
			"CustomResourceDefinition gpuclusters.nvidia.com",
			"CustomResourceDefinition nodefeaturegroups.nfd.k8s-sigs.io",
			"CustomResourceDefinition nodefeaturerules.nfd.k8s-sigs.io",
			"CustomResourceDefinition nodefeatures.nfd.k8s-sigs.io",
			"CustomResourceDefinition nvidiadrivers.nvidia.com"),
		Entry("a CRD of another ManagedResource in our control plane namespace",
			[]client.Object{crd("clusterpolicies.nvidia.com", origin("shoot--a--b/other"))},
			"CustomResourceDefinition clusterpolicies.nvidia.com"),
		Entry("a CRD of a ManagedResource with our name in another namespace",
			[]client.Object{crd("clusterpolicies.nvidia.com", origin("shoot--a--c/extension-gpu-nvidia"))},
			"CustomResourceDefinition clusterpolicies.nvidia.com"),
		Entry("a CRD with an origin that can't be parsed",
			[]client.Object{crd("clusterpolicies.nvidia.com", origin("a:b:"+ourOrigin))},
			"CustomResourceDefinition clusterpolicies.nvidia.com"),
		Entry("a CRD that we don't install", []client.Object{crd("certificates.cert-manager.io")}),
		Entry("a GPU Operator in any namespace",
			[]client.Object{deployment("tenant", "operator", isOperator)},
			"Deployment tenant/operator"),
		Entry("NFD in any namespace",
			[]client.Object{deployment("kube-system", "nfd-master", isNFD)},
			"Deployment kube-system/nfd-master"),
		Entry("a Deployment with both labels",
			[]client.Object{deployment("tenant", "both", isOperator, isNFD)},
			"Deployment tenant/both"),
		Entry("another Deployment", []client.Object{deployment("tenant", "web", label("app.kubernetes.io/name", "web"))}),
		Entry("a namespace gpu-operator",
			[]client.Object{operatorNamespace()},
			"Namespace gpu-operator"),
		Entry("another namespace", []client.Object{object("v1", "Namespace", "", "tenant")}),
		Entry("a ClusterPolicy",
			append(crds(origin(ourOrigin)), clusterPolicy("theirs")),
			"ClusterPolicy theirs"),
		Entry("a GPUCluster",
			append(crds(origin(ourOrigin)), gpuCluster("theirs")),
			"GPUCluster theirs"),
		Entry("only our objects",
			append(crds(origin(ourOrigin)),
				operatorNamespace(origin(ourOrigin)),
				deployment("gpu-operator", "gpu-operator", isOperator, origin(ourOrigin)),
				deployment("gpu-operator", "nfd-master", isNFD, origin(ourOrigin)),
				clusterPolicy("cluster-policy", origin(ourOrigin)),
			)),
		Entry("several foreign objects",
			[]client.Object{
				operatorNamespace(),
				deployment("gpu-operator", "nfd-master", isNFD),
				deployment("gpu-operator", "gpu-operator", isOperator),
				crd("nvidiadrivers.nvidia.com"),
				crd("clusterpolicies.nvidia.com"),
				gpuCluster("gpu-cluster"),
				clusterPolicy("cluster-policy"),
			},
			"ClusterPolicy cluster-policy",
			"CustomResourceDefinition clusterpolicies.nvidia.com",
			"CustomResourceDefinition nvidiadrivers.nvidia.com",
			"Deployment gpu-operator/gpu-operator",
			"Deployment gpu-operator/nfd-master",
			"GPUCluster gpu-cluster",
			"Namespace gpu-operator"),
	)

	DescribeTable("after the installation",
		func(ctx SpecContext, objects []client.Object, expected ...string) {
			Expect(foreign.Find(ctx, shootWith(neverFail, objects...), controlPlaneNamespace, true)).To(HaveExactElements(expected))
		},
		Entry("our ClusterPolicy", []client.Object{clusterPolicy("cluster-policy", origin(ourOrigin))}),
		Entry("a second ClusterPolicy",
			[]client.Object{clusterPolicy("cluster-policy", origin("some-cluster-id:"+ourOrigin)), clusterPolicy("theirs")},
			"ClusterPolicy theirs"),
		Entry("a GPUCluster",
			[]client.Object{clusterPolicy("cluster-policy", origin(ourOrigin)), gpuCluster("theirs")},
			"GPUCluster theirs"),
		Entry("anything else",
			append(crds(),
				operatorNamespace(),
				deployment("kube-system", "nfd-master", isNFD),
				deployment("tenant", "operator", isOperator),
			)),
	)

	DescribeTable("when the shoot doesn't have the kinds ClusterPolicy and GPUCluster",
		func(ctx SpecContext, noMatch error) {
			fail := func(kind string) error {
				return errors.Join(failFor("ClusterPolicy", noMatch)(kind), failFor("GPUCluster", noMatch)(kind))
			}
			for _, installed := range []bool{false, true} {
				Expect(foreign.Find(ctx, shootWith(fail), controlPlaneNamespace, installed)).To(BeEmpty())
			}
			By("still finding the rest")
			Expect(foreign.Find(ctx, shootWith(fail, operatorNamespace()), controlPlaneNamespace, false)).To(HaveExactElements("Namespace gpu-operator"))
		},
		Entry("the API group has other kinds", &meta.NoKindMatchError{
			GroupKind:        schema.GroupKind{Group: "nvidia.com", Kind: "ClusterPolicy"},
			SearchedVersions: []string{"v1"},
		}),
		// This is what the client returns in a new shoot.
		Entry("the API group is missing", &apiutil.ErrResourceDiscoveryFailed{
			{Group: "nvidia.com", Version: "v1"}: &meta.NoResourceMatchError{
				PartialResource: schema.GroupVersionResource{Group: "nvidia.com", Version: "v1"},
			},
		}),
	)

	DescribeTable("when a request fails",
		func(ctx SpecContext, installed bool, kind string, failure error) {
			// The foreign ClusterPolicy shows that the error isn't hidden behind an incomplete result.
			names, err := foreign.Find(ctx, shootWith(failFor(kind, failure), clusterPolicy("theirs")), controlPlaneNamespace, installed)
			Expect(err).To(MatchError(failure))
			Expect(err).To(MatchError(ContainSubstring(kind)))
			Expect(names).To(BeNil())
		},
		Entry("ClusterPolicy", false, "ClusterPolicy", apierrors.NewInternalError(errors.New("broken"))),
		Entry("GPUCluster", false, "GPUCluster", apierrors.NewInternalError(errors.New("broken"))),
		Entry("Deployment", false, "Deployment", apierrors.NewInternalError(errors.New("broken"))),
		Entry("CRD", false, "CustomResourceDefinition", apierrors.NewInternalError(errors.New("broken"))),
		Entry("Namespace", false, "Namespace", apierrors.NewInternalError(errors.New("broken"))),
		Entry("ClusterPolicy after the installation", true, "ClusterPolicy", apierrors.NewInternalError(errors.New("broken"))),
		Entry("GPUCluster after the installation", true, "GPUCluster", apierrors.NewInternalError(errors.New("broken"))),
		// Only a missing NVIDIA kind is normal.
		Entry("missing built-in kind", false, "Deployment", &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "apps", Kind: "Deployment"}}),
		Entry("list that isn't found", false, "ClusterPolicy", apierrors.NewNotFound(schema.GroupResource{Group: "nvidia.com", Resource: "clusterpolicies"}, "")),
	)
})
