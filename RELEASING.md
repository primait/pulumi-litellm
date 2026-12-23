# Releasing the provider

How to ship a new version of `pulumi-litellm`. The version is ours: it does not follow the Terraform provider or LiteLLM version.

| Step | How |
|---|---|
| 1. Upgrade the Terraform provider | Automatic PR every night, manual merge |
| 2. Bump `PROVIDER_VERSION` | Manual PR |
| 3. Push the tag | Manual |
| 4. Build and publish the release | Automatic |

Step 1 is only needed when the release should include a newer Terraform provider. Skip it when there is no open upgrade PR, or when you only want to release a change made in this repo, such as a fix in `provider/resources.go`.

## Before you start

You need write access to this repo and [mise](https://mise.jdx.dev), which installs the right version of every other tool. Run `mise trust` once in your clone.

## 1. Upgrade the Terraform provider

The `Upgrade provider` workflow opens a PR titled `Upgrade terraform-provider-litellm to vX.Y.Z`, with the schema and SDKs already regenerated.

1. Click **Approve workflows to run** on the PR. CI does not start by itself here, because a bot opened the PR.
2. Read the comment CI posts on the PR, "Does the PR have any schema changes?". If it says "No breaking changes found", go on. If it lists breaking changes, such as a removed field or a new required one, code that uses the provider may need changes: say so in the PR before merging.
3. Merge it once CI is green. GitHub may let you merge before that.

To get a specific version, run the workflow by hand with `version` set, without the `v`.

## 2. Bump the version

Choose the version:

- **Patch** (`0.3.0` → `0.3.1`): fixes only.
- **Minor** (`0.3.0` → `0.4.0`): new features, a Terraform provider upgrade or, while we are on `0.x`, a breaking change.

On a new branch from `master`, set `PROVIDER_VERSION` in the `Makefile`, then regenerate:

```sh
rm -rf .make
mise exec -- make schema generate_sdks
```

- `.make` is the build cache. If you keep it, `make` can skip the SDKs and leave the old version in them.
- Keep the order of the two targets: the SDKs are generated from the schema.
- If mise cannot install `golangci-lint`, run `export MISE_DISABLE_TOOLS=golangci-lint` and try again. It is not needed here.

Commit everything that changed and open a PR. A version-only bump changes the `Makefile` and files under `sdk/`.

Get a review and wait for CI to pass before merging: the build and tests do not run again on `master`.

## 3. Tag the release

After the PR is merged:

```sh
git switch master && git pull
git log -1 --oneline   # must be the version bump
grep '^PROVIDER_VERSION' Makefile
git tag v0.4.0
git push origin v0.4.0
```

If something else was merged after the bump, tag the bump commit instead: `git tag v0.4.0 <commit>`.

Check the tag twice before pushing it:

- **It must match `PROVIDER_VERSION`, with a `v` in front.** The SDK in the tagged commit downloads the plugin for the version written in its files.
- **It is permanent.** Tags in this repo cannot be moved or deleted.

## 4. Check the release

The tag starts the `release` workflow. When it is green, check that the [release](https://github.com/primait/pulumi-litellm/releases) has the plugin archives and a checksums file, and read the schema changes in its notes.

If the workflow fails:
- **Problem in the code:** fix it on `master` and release the next patch version. The failed tag stays unused.
