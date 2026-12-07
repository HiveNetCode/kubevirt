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
 * Copyright The HiveNetCode Authors.
 */

// Package gpudevicereport publishes each VMI's per-card GPU binding onto the VMI
// itself, as the AnnotationDevices annotation.
//
// The binding is a node-local fact: only virt-handler holds kubelet's Pod
// Resources API socket, so nothing outside the node can answer "which physical
// card does this VMI's launcher pod hold". The alternative to this annotation is
// a metrics scrape (kubevirt_vmi_gpu_info), which makes every consumer of the
// binding take a Prometheus dependency, a scrape interval of staleness, and a
// second source to reconcile against the VMI. An annotation is read from the
// object a consumer already watches, so the binding and the VMI can never
// disagree about which node the card belongs to.
package gpudevicereport

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	v1 "kubevirt.io/api/core/v1"
	"kubevirt.io/client-go/kubecli"
	"kubevirt.io/client-go/log"

	"kubevirt.io/kubevirt/pkg/monitoring/metrics/virt-handler/gpuinfo"
)

const (
	// AnnotationDevices carries the per-card binding of the VMI's launcher pod,
	// as a JSON array of {"pci_bdf","resource"} in ascending PCI BDF order. The
	// resource label is the device-plugin resource name (nvidia.com/...), so a
	// reader that wants a model renders it rather than having this annotation
	// pin a human-readable form that a plugin upgrade would make wrong.
	AnnotationDevices = "hivecompute.ai/gpu-devices"

	// AnnotationNodeGPUUUIDs is the BDF -> GPU UUID map published on the Node.
	// The node cannot derive it: the cards are bound to vfio-pci from boot, so
	// the NVIDIA driver never loads and NVML never sees them. It is captured
	// while the hardware is still visible (onboarding) or read from the hardware
	// inventory, and this reporter only joins it onto the binding it reports.
	//
	// Absent or partial is normal: a slot missing from the map is reported with
	// no UUID rather than a guess, and an absent map means no UUID is known at
	// all. Nothing else depends on it.
	AnnotationNodeGPUUUIDs = "hivecompute.ai/gpu-uuids"

	// DefaultInterval is how often the binding is re-read and, when it changed,
	// re-annotated. The socket is cheap to list and a binding only changes on
	// allocation, migration or release, so this is a freshness bound, not a
	// poll that anyone waits on.
	DefaultInterval = 30 * time.Second

	podPrefix = "virt-launcher-"
)

// device is one card, as the annotation encodes it. UUID is the hardware
// identity the node was told about; it is omitted when unknown.
type device struct {
	PCIBDF   string `json:"pci_bdf"`
	UUID     string `json:"uuid,omitempty"`
	Resource string `json:"resource"`
}

// Reporter annotates the VMIs on this node with the GPU devices their launcher
// pods hold. It is safe to run against an empty VMI store: a node with no GPU
// VMIs simply annotates nothing.
type Reporter struct {
	interval time.Duration
	nodeName string
	vmiStore cache.Store
	client   kubecli.KubevirtClient
}

// New builds a Reporter over the local VMI store. nodeName is the node this
// virt-handler runs on, and is what decides which VMIs the reporter touches.
func New(nodeName string, vmiStore cache.Store, client kubecli.KubevirtClient, interval time.Duration) *Reporter {
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Reporter{
		interval: interval,
		nodeName: nodeName,
		vmiStore: vmiStore,
		client:   client,
	}
}

// Run re-reads the node's bindings on a fixed interval until stopCh closes.
func (r *Reporter) Run(stopCh <-chan struct{}) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			r.reportOnce()
		}
	}
}

// reportOnce does one pass over the VMIs on this node.
//
// A failed socket read aborts the pass without touching any annotation: an
// unreadable socket says nothing about the bindings, and clearing them would
// publish "no cards" for a node that may hold several. A per-VMI failure is
// logged and the pass continues, since one unpatched VMI must not hold back the
// rest.
func (r *Reporter) reportOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	allocations, err := gpuinfo.FetchAllocations(ctx)
	if err != nil {
		log.Log.Warningf("Failed to read GPU allocations for VMI annotation: %v", err)
		return
	}

	byPod := make(map[string][]gpuinfo.GPUAllocation, len(allocations))
	for _, alloc := range allocations {
		byPod[alloc.PodName] = append(byPod[alloc.PodName], alloc)
	}
	uuids := r.gpuUUIDs(ctx)

	for _, obj := range r.vmiStore.List() {
		vmi, ok := obj.(*v1.VirtualMachineInstance)
		if !ok || vmi.Status.NodeName != r.nodeName || vmi.DeletionTimestamp != nil {
			continue
		}
		if err := r.apply(ctx, vmi, devicesFor(byPod, podsPrefix(vmi.Name), uuids)); err != nil {
			log.Log.Object(vmi).Warningf("Failed to annotate GPU devices: %v", err)
		}
	}
}

// devicesFor collects the cards of every launcher pod whose name starts with
// prefix. There is normally exactly one such pod; a migration briefly has two,
// and both are reported rather than picking one, because the union is what the
// node has allocated and dropping either would make the binding lie.
func podsPrefix(vmiName string) string {
	return podPrefix + vmiName + "-"
}

func devicesFor(byPod map[string][]gpuinfo.GPUAllocation, prefix string, uuids map[string]string) []device {
	var devices []device
	for pod, allocs := range byPod {
		if !strings.HasPrefix(pod, prefix) {
			continue
		}
		for _, alloc := range allocs {
			devices = append(devices, device{
				PCIBDF:   alloc.UUID,
				UUID:     uuids[alloc.UUID],
				Resource: alloc.Resource,
			})
		}
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].PCIBDF != devices[j].PCIBDF {
			return devices[i].PCIBDF < devices[j].PCIBDF
		}
		return devices[i].Resource < devices[j].Resource
	})
	return devices
}

// gpuUUIDs reads the BDF -> UUID map the node carries. A node that has no map,
// or a read that fails, yields no UUIDs: the binding is still reported without
// them, because the BDF is what the node can prove.
func (r *Reporter) gpuUUIDs(ctx context.Context) map[string]string {
	if r.nodeName == "" {
		return nil
	}
	node, err := r.client.CoreV1().Nodes().Get(ctx, r.nodeName, metav1.GetOptions{})
	if err != nil {
		log.Log.Warningf("Failed to read the node's GPU UUID map: %v", err)
		return nil
	}
	raw := node.Annotations[AnnotationNodeGPUUUIDs]
	if raw == "" {
		return nil
	}
	uuids := make(map[string]string)
	if err := json.Unmarshal([]byte(raw), &uuids); err != nil {
		log.Log.Warningf("Ignoring malformed %s on node %s: %v", AnnotationNodeGPUUUIDs, r.nodeName, err)
		return nil
	}
	return uuids
}

// apply writes the binding onto the VMI, or clears it when the VMI holds no
// cards. An unchanged annotation costs no write: every pass would otherwise
// bump the VMI's resourceVersion and wake every informer in the cluster.
func (r *Reporter) apply(ctx context.Context, vmi *v1.VirtualMachineInstance, devices []device) error {
	patch, changed := buildPatch(vmi.Annotations[AnnotationDevices], devices)
	if !changed {
		return nil
	}

	_, err := r.client.VirtualMachineInstance(vmi.Namespace).
		Patch(ctx, vmi.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// buildPatch renders the merge patch that sets the annotation to the binding,
// and reports whether the VMI needs it at all. An empty binding clears the
// annotation rather than writing an empty array: an absent key and "no cards"
// are different facts to a reader, and only the latter is what a node with no
// allocated cards can assert.
func buildPatch(existing string, devices []device) ([]byte, bool) {
	payload := ""
	if len(devices) > 0 {
		encoded, err := json.Marshal(devices)
		if err != nil {
			// Marshal of a struct of strings cannot fail; returning no patch
			// keeps the caller from writing a half-rendered binding.
			return nil, false
		}
		payload = string(encoded)
	}
	if existing == payload {
		return nil, false
	}

	value := "null"
	if payload != "" {
		value = quoted(payload)
	}
	return []byte(`{"metadata":{"annotations":{` + quoted(AnnotationDevices) + `:` + value + `}}}`), true
}

// quoted renders s as a JSON string, so the patch body cannot be broken by a
// label value that lands in the annotation.
func quoted(s string) string {
	encoded, err := json.Marshal(s)
	if err != nil {
		// json.Marshal of a string cannot fail; the fallback keeps the signature
		// free of an error a caller would have no way to act on.
		return `""`
	}
	return string(encoded)
}
