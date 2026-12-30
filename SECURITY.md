# Security

## Report a vulnerability

Please don't open a public issue. Report it privately on GitHub: [Report a vulnerability](https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/security/advisories/new). Only you and the maintainers can see the report.

Say which version is affected, what an attacker can do, and how to reproduce it.

## Supported versions

Only the newest release gets fixes.

## What belongs here

This repo is responsible for its own code, image, Helm chart and release workflow. Please report vulnerabilities in the software that it installs or uses to the projects themselves:

- GPU Operator, driver and other NVIDIA components: [NVIDIA](https://www.nvidia.com/en-us/security/)
- [Node Feature Discovery](https://github.com/kubernetes-sigs/node-feature-discovery)
- [Garden Linux NVIDIA installer](https://github.com/gardenlinux/gardenlinux-nvidia-installer)
- [Gardener](https://github.com/gardener/gardener/security/policy)

A known vulnerability in a dependency of our image isn't a secret, so a normal issue is fine. A daily scan looks for them, too.
