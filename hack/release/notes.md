{{- /* The template of the release notes, see notes.go. */ -}}
{{- $repo := "opendefensecloud/gardener-extension-gpu-nvidia" -}}
{{- $image := "ghcr.io/opendefensecloud/gardener-extension-gpu-nvidia" -}}
{{- $chart := "ghcr.io/opendefensecloud/charts/gardener-extension-gpu-nvidia" -}}
{{- $identity := printf "https://github.com/%s/.github/workflows/release.yaml@refs/tags/%s" $repo .Tag -}}
This Gardener extension installs NVIDIA's GPU Operator in shoots with GPU worker pools. The [README](https://github.com/{{ $repo }}/blob/{{ .Tag }}/README.md) says how to register it and what to know before you use it.

> [!WARNING]
> The tests of this release ran without a GPU and without a gardenlet. With real GPUs, only v0.1.0 has run so far, in one Gardener landscape. Nobody has confirmed yet that the last GPU worker pool can be removed from a running shoot there. Try this release on a shoot that nobody depends on first.

If you update from v0.1.0:

- Every gardenlet needs {{ .Gardener }} or newer. With an older one, the installation fails.
- Gardener's health checks don't cover the pods of the extension any more, so that an outage no longer blocks the other shoots of the seed. [Set up your own alert](https://github.com/{{ $repo }}/blob/{{ .Tag }}/README.md#in-operation) instead.

## Content

| Artifact | Reference |
|---|---|
| Image for linux/amd64 and linux/arm64 | `{{ $image }}:{{ .Tag }}@{{ .ImageDigest }}` |
| Helm chart | `{{ $chart }}:{{ .Tag }}@{{ .ChartDigest }}` |
| `extension.yaml` | Attached to this release. It registers the extension with Gardener and refers to the chart by its digest. |

## Versions

| Component | Version |
|---|---|
| Gardener, built and tested with | {{ .Gardener }} |
| Oldest supported gardenlet | {{ .Gardener }} |
| NVIDIA GPU Operator | {{ .GPUOperator }} |
| NVIDIA driver branch | {{ .Driver }} |
| Garden Linux NVIDIA installer | {{ .Installer }} |

GPU nodes need amd64 and one of these Garden Linux versions: {{ .OSVersions }}

## Known vulnerabilities

When the image was built, a scan with grype found no known vulnerabilities in it, apart from the exceptions. An exception is a finding that doesn't affect the image. It has a reason and an expiry date.

{{ .Exceptions }}

The scan only covers the image of this extension, not NVIDIA's images, which the extension installs in shoots. Those have known vulnerabilities.

## Verify the signatures

This needs [cosign](https://github.com/sigstore/cosign) 3 and the [GitHub CLI](https://cli.github.com). `gh` needs a login (`gh auth login`). If it can't read the image or the chart, log in to `ghcr.io`, too. The first command checks that the release workflow of this repo has signed the image and the chart:

```sh
cosign verify \
  --certificate-identity {{ $identity }} \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  {{ $image }}@{{ .ImageDigest }} \
  {{ $chart }}@{{ .ChartDigest }}
```

These check where the image and the chart were built (provenance):

```sh
gh attestation verify oci://{{ $image }}@{{ .ImageDigest }} \
  --repo {{ $repo }} \
  --cert-identity {{ $identity }}
gh attestation verify oci://{{ $chart }}@{{ .ChartDigest }} \
  --repo {{ $repo }} \
  --cert-identity {{ $identity }}
```

And these check the list of components (SBOM) of the image, one per platform. Add `--format json` to see it.

```sh
# linux/amd64
gh attestation verify oci://{{ $image }}@{{ .AMD64Digest }} \
  --repo {{ $repo }} \
  --cert-identity {{ $identity }} \
  --predicate-type https://spdx.dev/Document/v2.3
# linux/arm64
gh attestation verify oci://{{ $image }}@{{ .ARM64Digest }} \
  --repo {{ $repo }} \
  --cert-identity {{ $identity }} \
  --predicate-type https://spdx.dev/Document/v2.3
```
