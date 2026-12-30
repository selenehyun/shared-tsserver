# Releasing

This page is for maintainers.

## Release a version

Push a tag such as `v1.2.3` from the reviewed `main` branch. [The workflow](../.github/workflows/release.yml) then:

1. Builds the four compressed executables and `latest.json` twice and compares them byte for byte.
2. Tests them on macOS and Linux, each on arm64 and x64. Support for a Linux platform rests on its job passing.
3. Publishes the GitHub release and the npm packages in two separate jobs, so one can fail without the other. The npm packages contain the same executables, and the four native ones go out before `shared-tsserver`.

Before the first tag, make the GitHub repository public, which npm provenance requires. Set up the protected `release` environment and enable immutable releases. Keep unreviewed commits from creating release tags.

To build the assets locally, run `python3 scripts/release.py 1.2.3 dist` on macOS. It needs macOS for the ad-hoc signatures.

## Set up npm

The owner needs publishing rights for five packages:

- `shared-tsserver`
- `shared-tsserver-darwin-arm64`
- `shared-tsserver-darwin-x64`
- `shared-tsserver-linux-arm64`
- `shared-tsserver-linux-x64`

### Create a new package name

A name must exist before its trusted publisher can be configured.

1. Build a separate bootstrap version with `scripts/release.py`. Leave the first real version free for the tag workflow.
2. Create the five package directories with `scripts/npm-pack.py`.
3. In each directory, run `npm stage publish --tag bootstrap`. Use npm 11.15.0 or later, Node.js 22.14.0 or later and the owner's local session.
4. Review and approve each one under **Staged Packages** on npmjs.com with 2FA.

This avoids publishing the release version by hand. See [staged publishing](https://docs.npmjs.com/staged-publishing/).

### Connect the workflow

For each package, open **Settings → Trusted publishing** and add **GitHub Actions** with:

- owner `selenehyun`
- repository `shared-tsserver`
- workflow `release.yml`
- environment `release`
- `npm publish` under **Allowed actions**

The workflow uses GitHub OIDC and provenance, so it needs no npm token. After the first successful trusted publish, the owner can restrict token publishing in the package settings. See [trusted publishing](https://docs.npmjs.com/trusted-publishers/).
