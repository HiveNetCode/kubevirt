/*
 * This file is part of the KubeVirt project
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 *
 * Copyright The KubeVirt Authors.
 */

package gpuinfo

import (
	"context"
	"net"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"

	v1 "kubevirt.io/api/core/v1"

	"kubevirt.io/kubevirt/pkg/monitoring/metrics/virt-handler/gpuinfo/podresources"
)

// emptyListerWatcher lists nothing and emits no events.
type emptyListerWatcher struct{}

func (emptyListerWatcher) List(metav1.ListOptions) (runtime.Object, error) {
	return &v1.VirtualMachineInstanceList{}, nil
}

func (emptyListerWatcher) Watch(metav1.ListOptions) (watch.Interface, error) {
	return watch.NewEmptyWatch(), nil
}

// fakeInformer builds a non-nil SharedIndexInformer with the standard
// namespace index, satisfying the collector's informer gating without any
// VMI registration.
func fakeInformer() cache.SharedIndexInformer {
	return cache.NewSharedIndexInformer(
		emptyListerWatcher{},
		&v1.VirtualMachineInstance{},
		0,
		cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc},
	)
}

// startFakePodResourcesServer serves a canned List response on a unix socket
// and returns the socket path, so the fetch path is tested end to end through
// the real dial.
func startFakePodResourcesServer(response *podresources.ListPodResourcesResponse) string {
	dir, err := os.MkdirTemp("", "pod-resources")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = os.RemoveAll(dir) })

	socketPath := filepath.Join(dir, "kubelet.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(GinkgoT().Context(), "unix", socketPath)
	Expect(err).NotTo(HaveOccurred())

	server := grpc.NewServer()
	server.RegisterService(&grpc.ServiceDesc{
		ServiceName: "v1.PodResourcesLister",
		HandlerType: (*interface{})(nil),
		Methods: []grpc.MethodDesc{{
			MethodName: "List",
			Handler: func(_ interface{}, _ context.Context, dec func(interface{}) error, _ grpc.UnaryServerInterceptor) (interface{}, error) {
				in := new(podresources.ListPodResourcesRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				return response, nil
			},
		}},
	}, nil)

	go func() { _ = server.Serve(listener) }()
	DeferCleanup(server.Stop)

	return socketPath
}

var _ = Describe("fetchGPUAllocations", func() {
	setSocket := func(path string) {
		old := podResourcesSocket
		podResourcesSocket = path
		DeferCleanup(func() { podResourcesSocket = old })
	}

	It("returns only the nvidia allocations of virt-launcher pods", func() {
		setSocket(startFakePodResourcesServer(&podresources.ListPodResourcesResponse{
			PodResources: []*podresources.PodResources{
				{
					Name:      "virt-launcher-abc",
					Namespace: "default",
					Containers: []*podresources.ContainerResources{{
						Name: "compute",
						Devices: []*podresources.ContainerDevices{
							{ResourceName: "nvidia.com/gpu", DeviceIds: []string{"gpu-uuid-1", "gpu-uuid-2"}},
							{ResourceName: "intel.com/fpga", DeviceIds: []string{"fpga-0"}},
						},
					}},
				},
				{
					Name:      "other-pod",
					Namespace: "default",
					Containers: []*podresources.ContainerResources{{
						Devices: []*podresources.ContainerDevices{
							{ResourceName: "nvidia.com/gpu", DeviceIds: []string{"gpu-uuid-3"}},
						},
					}},
				},
			},
		}))

		allocations, err := (&gpuInfoCache{vmiInformer: fakeInformer()}).fetchGPUAllocations()
		Expect(err).NotTo(HaveOccurred())
		Expect(allocations).To(Equal([]GPUAllocation{
			{Namespace: "default", PodName: "virt-launcher-abc", Resource: "nvidia.com/gpu", UUID: "gpu-uuid-1"},
			{Namespace: "default", PodName: "virt-launcher-abc", Resource: "nvidia.com/gpu", UUID: "gpu-uuid-2"},
		}))
	})

	It("returns an empty result when no virt-launcher pod has nvidia resources", func() {
		setSocket(startFakePodResourcesServer(&podresources.ListPodResourcesResponse{
			PodResources: []*podresources.PodResources{{
				Name:      "other-pod",
				Namespace: "default",
				Containers: []*podresources.ContainerResources{{
					Devices: []*podresources.ContainerDevices{
						{ResourceName: "nvidia.com/gpu", DeviceIds: []string{"gpu-uuid-1"}},
					},
				}},
			}},
		}))

		allocations, err := (&gpuInfoCache{vmiInformer: fakeInformer()}).fetchGPUAllocations()
		Expect(err).NotTo(HaveOccurred())
		Expect(allocations).To(BeEmpty())
	})

	It("populates the cache through get()", func() {
		setSocket(startFakePodResourcesServer(&podresources.ListPodResourcesResponse{
			PodResources: []*podresources.PodResources{{
				Name:      "virt-launcher-abc",
				Namespace: "default",
				Containers: []*podresources.ContainerResources{{
					Devices: []*podresources.ContainerDevices{
						{ResourceName: "nvidia.com/gpu", DeviceIds: []string{"gpu-uuid-1"}},
					},
				}},
			}},
		}))

		c := &gpuInfoCache{nodeName: "node-a", vmiInformer: fakeInformer()}
		Expect(c.get()).To(HaveLen(1))
	})

	It("fails when the pod-resources socket is absent", func() {
		setSocket(filepath.Join(GinkgoT().TempDir(), "kubelet.sock"))

		_, err := (&gpuInfoCache{vmiInformer: fakeInformer()}).fetchGPUAllocations()
		Expect(err).To(HaveOccurred())
	})
})
