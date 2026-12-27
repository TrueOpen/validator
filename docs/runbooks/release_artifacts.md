# Release Artifacts

How a `noded` release is produced, signed, distributed and — if necessary —
rolled back.

## Artifacts

| Artifact | Produced by | Consumed by |
|---|---|---|
| Source tarball `noded-<version>-source.tar.gz` | `git archive` on the tag | Checking the binaries against the source |
| Platform binaries `noded-<version>-<os>-<arch>.tar.gz` | `.github/workflows/release.yml` | Most validators |
| Container image `ghcr.io/trueopen/noded:<version>` | `Dockerfile`, multi-stage | Containerised validators, Kubernetes, compose |

## Versioning

- Semantic versioning: `vMAJOR.MINOR.PATCH`, optionally with an `-rc.N` or
  `-beta.N` suffix.
- Mainnet starts at `v1.0.0`. Only the lead maintainer can push a tag.
- Testnet uses `v0.MAJOR.MINOR-testnet.N`.
- A pushed tag is never deleted. A fix ships as a new patch tag; tags are never
  force-pushed.

Every tag's changelog entry states the specification sections involved, any
breaking change with a link to its PR, and any upstream Cosmos SDK or CometBFT
version bump.

## Producing a release

```
1. Review and merge every target PR into main.
2. Confirm `make test` is green.
3. Rehearse the release workflow on a fork; see below.
4. Tag and push:
     git tag -s v1.2.3 -m "release v1.2.3"
     git push origin v1.2.3
5. The release workflow builds the platform binaries and uploads them to a
   draft release.
6. The maintainer publishes the release.
```

### Rehearsal on a fork

Run the release workflow once on a fork before pushing the release tag. Do not
use this repository for it: a pushed tag is never deleted.

1. Push the commit to be released to the fork, and enable Actions there.
2. Push a signed tag, made with `git tag -s` like the real one. Give it a name
   of the same kind, because the version decides the build tag.
3. Check that the workflow finishes and the draft release holds every platform
   archive and `SHA256SUMS.txt`.
4. Check that the `commit` in `noded version --long` of the released binary is
   the output of `git rev-parse HEAD`, which is the commit and not the tag
   object.
5. Build the same tag with `make release-binary` in a fresh clone of the fork and
   compare the SHA-256 of the two binaries.

Building the same artifacts by hand:

```bash
# source tarball
git archive --format=tar.gz --prefix=noded-v1.2.3/ v1.2.3 -o noded-v1.2.3-source.tar.gz
sha256sum noded-v1.2.3-source.tar.gz

# container image
docker build \
    --build-arg VERSION=v1.2.3 \
    --build-arg COMMIT=$(git rev-parse HEAD) \
    --build-arg BUILD_TAGS=mainnet \
    -t ghcr.io/trueopen/noded:v1.2.3 \
    -t ghcr.io/trueopen/noded:latest \
    .
```

## Signing and verification

Attach a signed `SHA256SUMS.txt` to the release:

```bash
sha256sum noded-v1.2.3-*.tar.gz > SHA256SUMS.txt
gpg --armor --detach-sign --output SHA256SUMS.txt.asc SHA256SUMS.txt
```

A validator verifies it with:

```bash
gpg --verify SHA256SUMS.txt.asc SHA256SUMS.txt
sha256sum -c SHA256SUMS.txt
```

Container images are signed with [cosign](https://github.com/sigstore/cosign)
keyless:

```bash
cosign sign ghcr.io/trueopen/noded:v1.2.3

cosign verify ghcr.io/trueopen/noded:v1.2.3 \
    --certificate-identity-regexp "https://github.com/TrueOpen/node/.*" \
    --certificate-oidc-issuer "https://token.actions.githubusercontent.com"
```

`make release-binary` compiles in the pinned container of the Dockerfile, so the
same tag built on different machines produces the same binary. Before a mainnet
release, verify that on three machines:

```bash
git clone --branch v1.2.3 https://github.com/TrueOpen/validator.git noded-v1.2.3
cd noded-v1.2.3
git status --porcelain          # must print nothing
make release-binary VERSION=v1.2.3 BUILD_TAGS=mainnet
sha256sum build/release/linux-amd64/noded
```

Always use a fresh clone. The build copies the whole working directory, so an
uncommitted change or an untracked file changes the binary.

This applies to v0.6.19 and later. Earlier versions were built in another way
and cannot be reproduced with `make release-binary`; for those, compare with the
checksum published for that version.

### Which binary a validator runs

Every validator of a network runs the same published binary. Before the first
start and before every upgrade, compare its SHA-256 with the one in the release
and in the upgrade announcement, and compare the running process as well:

```bash
sha256sum /proc/$(pgrep -x noded)/exe
```

Do not run the output of `make build` or `go build` on a validator, even from the
same tag. To check the published binary against the source, build it with
`make release-binary` and compare the checksums.

## Distribution

| Channel | Content | Access |
|---|---|---|
| GitHub Releases | Source and platform tarballs, `SHA256SUMS.txt` and its signature | Public |
| GHCR | Container image | Public |
| Announcement | Tag, upgrade height, proposal id | Mailing list, chat, social |

Never publish a mainnet binary to an unofficial mirror, and never rewrite a
published `SHA256SUMS.txt`.

## Running the image

```bash
docker pull ghcr.io/trueopen/noded:v1.2.3

# initialise the node home on a persistent volume
docker run --rm -v trueopen-data:/home/noded/.node ghcr.io/trueopen/noded:v1.2.3 \
    init my-validator --chain-id trueopen-mainnet-1

docker run -d --name noded \
    -v trueopen-data:/home/noded/.node \
    -p 26656:26656 -p 26657:26657 -p 1317:1317 -p 9090:9090 -p 26660:26660 \
    ghcr.io/trueopen/noded:v1.2.3
```

```yaml
services:
  noded:
    image: ghcr.io/trueopen/noded:v1.2.3
    container_name: noded
    restart: unless-stopped
    volumes:
      - trueopen-data:/home/noded/.node
    ports:
      - "26656:26656"              # p2p
      - "127.0.0.1:26657:26657"    # CometBFT RPC, loopback only
      - "127.0.0.1:1317:1317"      # REST
      - "127.0.0.1:9090:9090"      # gRPC
      - "127.0.0.1:26660:26660"    # Prometheus
    stop_grace_period: 60s

volumes:
  trueopen-data:
```

Hardening for mainnet:

- Expose only `26656` publicly. Keep RPC, REST, gRPC and Prometheus on loopback
  or behind a VPN.
- Mount `priv_validator_key.json` read-only, or use a remote signer.
- Keep `stop_grace_period` at 60s or more so an IAVL commit completes before the
  process exits.

## Pre-release checklist

- [ ] `make test` green
- [ ] `make test-race` green
- [ ] `make lint` reports no errors
- [ ] Specification changes listed in the changelog
- [ ] For a breaking change, the template checklist is answered in the tag notes
- [ ] `docker build .` succeeds
- [ ] The release workflow ran on a fork with a signed tag, and the commit and checksum matched
- [ ] `noded version` matches the tag; for mainnet `noded version --long` shows `build_tags: mainnet`
- [ ] A single-node localnet produces blocks
- [ ] `SHA256SUMS.txt` generated and GPG-signed
- [ ] Container image signed with cosign

## Rollback

If a published release turns out to crash or diverge:

1. Mark the affected assets as pre-release immediately, so no new validator
   pulls them.
2. Announce "do not upgrade to vX.Y.Z; stay on vX.Y.(Z-1)".
3. Tag `vX.Y.(Z+1)` through the full release process.
4. Validators that already upgraded follow the downgrade window in
   `upgrade_reset_live_migration.md`.

Never delete a published tag, never force-push one to a different commit, and
never modify a published `SHA256SUMS.txt`. Any of the three permanently breaks
the chain of trust validators rely on.

## Testnet versus mainnet

| | Testnet | Mainnet |
|---|---|---|
| Build tag | none | `-tags mainnet` |
| Image tag suffix | `-testnet` | none |
| GPG signature | one signer | at least two co-signers |
| Reproducible build check | one machine | three machines |
| Announcement period | 1 day or more | 7 days or more |
| Downgrade window | 100 blocks or more | 500 blocks or more |

The release workflow picks the build tag from the version: `v0.*` and
`*-testnet*` are built without it, everything else with `-tags mainnet`. By hand,
use `make build BUILD_TAGS=mainnet` or `docker build --build-arg
BUILD_TAGS=mainnet`. `noded version --long` prints the tag.

`noded start` refuses to run without a usable `config/vrf_key.json` on any chain
that is neither a test chain nor the public testnet. With the tag it refuses on
those too. RPC, seed and plain full nodes set `[beacon] vrf-key-required = false`.
The check is local: it never changes whether a proposal is accepted or rejected,
and `export`, `rollback` and `prune` do not need the key.

All mainnet safeguards are chosen by the chain name. So a binary with the tag
refuses to start a genesis whose chain-id is a test name or a testnet name, and
`genesis validate` reports it. A node of a running chain is not affected.

Name a release candidate for the testnet `vX.Y.Z-testnet.N`. `vX.Y.Z-rc.N` gets
the mainnet tag, and a testnet node without a key would refuse to start on it.

## Frozen

Changing any of these requires lead maintainer sign-off:

- The set of three artifact kinds.
- The image base, `debian:trixie-slim`, which fixes libc compatibility.
- The non-root `noded` user at uid 1000.
- The five published ports: 26656, 26657, 1317, 9090, 26660.

Not frozen: which platforms the binaries target, the image tag scheme, and the
CI wiring itself.

## Related

- `Dockerfile` and `.dockerignore`
- `.github/workflows/release.yml`
- `build_and_test.md` — building on each platform
- `upgrade_reset_live_migration.md` — upgrade paths
- `mainnet_devnet_config.md` — per-environment differences
- `operator_daily_ops.md` — day-to-day operations
- `../templates/breaking_change_migration.md` — breaking-change PR template
