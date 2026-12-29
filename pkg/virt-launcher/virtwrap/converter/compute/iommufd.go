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
 *
 */

package compute

import (
	v1 "kubevirt.io/api/core/v1"

	"kubevirt.io/kubevirt/pkg/virt-launcher/virtwrap/api"
)

type IOMMUFDConfigurator struct {
	iommufdEnabled bool
}

func NewIOMMUFDConfigurator(iommufdEnabled bool) IOMMUFDConfigurator {
	return IOMMUFDConfigurator{
		iommufdEnabled: iommufdEnabled,
	}
}

func (i IOMMUFDConfigurator) Configure(_ *v1.VirtualMachineInstance, domain *api.Domain) error {
	// Only a domain with passthrough host devices needs the IOMMUFD backend.
	// Emitting <iommufd fdgroup='iommu'/> on a plain CPU domain makes libvirt
	// require the "iommu" fdgroup on every host that touches the domain XML --
	// including a live-migration target, which has no way to be associated
	// with the source's FD before the incoming domain is defined -- and the
	// migration then fails with "file descriptor group 'iommu' was not
	// associated with the domain".
	if i.iommufdEnabled && len(domain.Spec.Devices.HostDevices) > 0 {
		domain.Spec.IOMMUFD = &api.IOMMUFD{
			Enabled: "yes",
			FDGroup: "iommu",
		}
	}

	return nil
}
