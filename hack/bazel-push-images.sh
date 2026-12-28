#!/bin/bash
#
# This file is part of the KubeVirt project
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# Copyright 2019 Red Hat, Inc.
#

set -e

source hack/common.sh
source hack/bootstrap.sh
source hack/config.sh

# Core images for all architectures
default_targets="
    virt-operator
    virt-api
    virt-controller
    virt-handler
    virt-launcher
    virt-exportserver
    virt-exportproxy
    virt-synchronization-controller
    alpine-container-disk-demo
    fedora-with-test-tooling-container-disk
    vm-killer
    sidecar-shim
    disks-images-provider
    libguestfs-tools
    test-helpers
    alpine-with-test-tooling-container-disk
"

# Add additional images for s390x only
if [[ "${ARCHITECTURE}" == "s390x" || "${ARCHITECTURE}" == "crossbuild-s390x" ]]; then
    default_targets+="
        s390x-guestless-kernel
    "
fi

# Add additional images for x86_64 only
if [[ "${ARCHITECTURE}" != "s390x" && "${ARCHITECTURE}" != "crossbuild-s390x" &&
    "${ARCHITECTURE}" != "aarch64" && "${ARCHITECTURE}" != "crossbuild-aarch64" ]]; then
    default_targets+="
        fedora-realtime-container-disk
        network-passt-binding-cni
        alpine-ext-kernel-boot-demo
    "
fi

# Add additional images for non-s390x architectures (x86_64 + aarch64)
if [[ "${ARCHITECTURE}" != "s390x" && "${ARCHITECTURE}" != "crossbuild-s390x" ]]; then
    default_targets+="
        conformance
        pr-helper
        example-hook-sidecar
        example-disk-mutation-hook-sidecar
        example-cloudinit-hook-sidecar
        example-node-hook-plugin
        test-launcher-hook-sidecar
        cirros-container-disk-demo
        cirros-custom-container-disk-demo
        virtio-container-disk
        winrmcli
        network-passt-binding
        test-network-vhostuser-dra-binding
    "
fi

PUSH_TARGETS=(${PUSH_TARGETS:-${default_targets}})

# The OVH registry rate-limits bursts of pushes (HTTP 429 Too Many Requests)
# and occasionally drops connections mid-push. Retry a failed image push with
# exponential backoff instead of failing the whole build. Only transient
# failures are retried; a plain build/auth error fails immediately.
push_image() {
    local target="${1}" repository="${2}" tag="${3}"
    local max_attempts=6 attempt=1 delay=30
    local log
    log=$(mktemp)
    trap 'rm -f "${log}"' RETURN

    until bazel run \
        --config=${ARCHITECTURE} ${BAZEL_CS_CONFIG} \
        "//:push-${target}" -- --registry "${docker_prefix}" --repository "${repository}" --tag "${tag}" \
        >"${log}" 2>&1; do
        if ! grep -qiE '429|too many requests|502|503|504|connection reset|connection refused|EOF|timeout|temporary failure' "${log}"; then
            cat "${log}"
            return 1
        fi
        if (( attempt >= max_attempts )); then
            cat "${log}"
            echo "push of ${target}:${tag} still failing after ${attempt} attempts" >&2
            return 1
        fi
        echo "push of ${target}:${tag} hit a transient registry failure (attempt ${attempt}/${max_attempts}); retrying in ${delay}s" >&2
        tail -5 "${log}" >&2
        sleep "${delay}"
        attempt=$((attempt + 1))
        delay=$(( delay * 2 > 300 ? 300 : delay * 2 ))
    done
    rm -f "${log}"
    trap - RETURN
}

for tag in ${docker_tag} ${docker_tag_alt}; do
    for target in ${PUSH_TARGETS[@]}; do
        push_image "${target}" "${image_prefix}${target}" "${tag}"
    done
done

# for the imagePrefix operator test
if [[ $image_prefix_alt ]]; then
    for target in ${PUSH_TARGETS[@]}; do
        push_image "${target}" "${image_prefix_alt}${target}" "${docker_tag}"
    done
fi

rm -rf ${DIGESTS_DIR}/${ARCHITECTURE}
mkdir -p ${DIGESTS_DIR}/${ARCHITECTURE}

for target in ${PUSH_TARGETS[@]}; do
    dir=${DIGESTS_DIR}/${ARCHITECTURE}/${target}
    mkdir -p ${dir}
    touch ${dir}/${target}.image
done
