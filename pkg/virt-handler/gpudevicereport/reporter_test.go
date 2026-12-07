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

package gpudevicereport

import (
	"testing"

	"kubevirt.io/kubevirt/pkg/monitoring/metrics/virt-handler/gpuinfo"
)

func TestDevicesFor(t *testing.T) {
	tests := []struct {
		name   string
		byPod  map[string][]gpuinfo.GPUAllocation
		prefix string
		uuids  map[string]string
		want   []device
	}{
		{
			name:   "no allocations at all",
			byPod:  map[string][]gpuinfo.GPUAllocation{},
			prefix: "virt-launcher-a-",
			want:   nil,
		},
		{
			name: "one pod, two cards, sorted by BDF",
			byPod: map[string][]gpuinfo.GPUAllocation{
				"virt-launcher-a-xyz": {
					{PodName: "virt-launcher-a-xyz", UUID: "0000:81:00.0", Resource: "nvidia.com/GB202_GEFORCE_RTX_5090"},
					{PodName: "virt-launcher-a-xyz", UUID: "0000:41:00.0", Resource: "nvidia.com/GB202_GEFORCE_RTX_5090"},
				},
			},
			prefix: "virt-launcher-a-",
			want: []device{
				{PCIBDF: "0000:41:00.0", Resource: "nvidia.com/GB202_GEFORCE_RTX_5090"},
				{PCIBDF: "0000:81:00.0", Resource: "nvidia.com/GB202_GEFORCE_RTX_5090"},
			},
		},
		{
			// A migration briefly runs two launcher pods for one VMI. Both hold
			// cards, so both are reported; picking one would understate the node.
			name: "migration reports both pods",
			byPod: map[string][]gpuinfo.GPUAllocation{
				"virt-launcher-a-old": {{PodName: "virt-launcher-a-old", UUID: "0000:41:00.0", Resource: "nvidia.com/GB202"}},
				"virt-launcher-a-new": {{PodName: "virt-launcher-a-new", UUID: "0000:81:00.0", Resource: "nvidia.com/GB202"}},
			},
			prefix: "virt-launcher-a-",
			want: []device{
				{PCIBDF: "0000:41:00.0", Resource: "nvidia.com/GB202"},
				{PCIBDF: "0000:81:00.0", Resource: "nvidia.com/GB202"},
			},
		},
		{
			// The node's BDF -> UUID map is joined onto the binding; a slot
			// missing from the map keeps no UUID rather than a guess.
			name: "known UUIDs join by BDF, unknown slots stay empty",
			byPod: map[string][]gpuinfo.GPUAllocation{
				"virt-launcher-a-xyz": {
					{PodName: "virt-launcher-a-xyz", UUID: "0000:41:00.0", Resource: "nvidia.com/GB202"},
					{PodName: "virt-launcher-a-xyz", UUID: "0000:81:00.0", Resource: "nvidia.com/GB202"},
				},
			},
			prefix: "virt-launcher-a-",
			uuids:  map[string]string{"0000:41:00.0": "GPU-3f2a1b4c"},
			want: []device{
				{PCIBDF: "0000:41:00.0", UUID: "GPU-3f2a1b4c", Resource: "nvidia.com/GB202"},
				{PCIBDF: "0000:81:00.0", Resource: "nvidia.com/GB202"},
			},
		},
		{
			// "a" must not capture "ab"'s pod.
			name: "another VMI's pod is not captured",
			byPod: map[string][]gpuinfo.GPUAllocation{
				"virt-launcher-ab-xyz": {{PodName: "virt-launcher-ab-xyz", UUID: "0000:41:00.0", Resource: "nvidia.com/GB202"}},
			},
			prefix: "virt-launcher-a-",
			want:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := devicesFor(tt.byPod, tt.prefix, tt.uuids)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d devices, want %d: %+v", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("device %d: got %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestBuildPatch(t *testing.T) {
	binding := `[{"pci_bdf":"0000:41:00.0","resource":"nvidia.com/GB202"}]`

	tests := []struct {
		name     string
		existing string
		devices  []device
		want     string
		changed  bool
	}{
		{
			name:     "unchanged binding costs no write",
			existing: binding,
			devices:  []device{{PCIBDF: "0000:41:00.0", Resource: "nvidia.com/GB202"}},
			changed:  false,
		},
		{
			name:    "first binding is written",
			devices: []device{{PCIBDF: "0000:41:00.0", Resource: "nvidia.com/GB202"}},
			want:    `{"metadata":{"annotations":{"hivecompute.ai/gpu-devices":"` + `[{\"pci_bdf\":\"0000:41:00.0\",\"resource\":\"nvidia.com/GB202\"}]` + `"}}}`,
			changed: true,
		},
		{
			// Released cards clear the key: an absent annotation and an empty
			// array are different facts, and only the former means "unknown".
			name:     "released cards clear the annotation",
			existing: binding,
			want:     `{"metadata":{"annotations":{"hivecompute.ai/gpu-devices":null}}}`,
			changed:  true,
		},
		{
			name:    "no binding and no existing annotation costs no write",
			devices: nil,
			changed: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := buildPatch(tt.existing, tt.devices)
			if changed != tt.changed {
				t.Fatalf("changed = %v, want %v", changed, tt.changed)
			}
			if !tt.changed {
				return
			}
			if string(got) != tt.want {
				t.Errorf("patch = %s\nwant     %s", got, tt.want)
			}
		})
	}
}
