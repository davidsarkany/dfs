# Releases

This is for maintainers. A release is a Git tag on `main`: `v1.2.3` makes the image
`ghcr.io/davidsarkany/dfs:1.2.3`. A tag on any other commit is refused. First, give the version a heading in
[CHANGELOG.md](../CHANGELOG.md), like `## 1.2.3`. That part becomes the text of the release on GitHub.

```sh
git switch main
git pull
git tag -m "DFS 1.2.3" v1.2.3
git push origin v1.2.3
```

The [workflow](../.github/workflows/release.yml) runs all tests, builds one image for amd64 and arm64 without a
name, and tries exactly this image on a machine of each kind: it must start, become healthy, say the right
version, and take and return a file. Then the same image must pass the
[acceptance test](../CONTRIBUTING.md#acceptance-test) with 10 GB, again on both. Only then does the image get the
name of its version. Nothing is built again after the trial.

- **Valid tags** are `v` and a version as in [SemVer](https://semver.org), without leading zeros and without build
  metadata like `+5`. Any other tag that begins with `v` fails in the first job and releases nothing.
- **A trial version** has a suffix, like `v1.2.3-rc.1`. It is released in the same way, but never becomes
  `latest`.
- **`latest`** is the highest version that is not a trial version. A correction of an older version, like
  `1.0.5` after `1.1.0`, does not become `latest`. The sample for Compose does not use it, so that nobody
  upgrades the database without wanting to.
- **An existing version is never replaced.** If something is wrong with it, release the next one.

## If a release fails

There is no image with that version, unless the job `release` itself has failed. What to do depends on the
reason:

- **Something outside of DFS**, like the network: select **Re-run failed jobs**. If `release` had already named the
  version but not `latest`, that finishes it. `release` refuses if the trials and the acceptance tests were of
  different images; then select **Re-run all jobs**. But never do that once the version has its name: it builds
  another image, and a version is never replaced.
- **A release on GitHub that is a draft or of the wrong kind** already exists for the tag: delete it, but not the
  tag, and select **Re-run failed jobs**.
- **The acceptance test**: the end of its log says why, and the first line has the seed. If the reason is the
  machine, like too little space, run it again. Otherwise, repeat it by hand with `--seed <seed>`, and treat it as
  a mistake in the code. Do not just run it again until it passes: a failure that comes and goes is one too.
- **A mistake in the code**: correct it on `main` and release the next version. For a trial version, that is
  `v1.2.3-rc.2`. A tag that has already released something must not be moved.

An image that was built but not released stays in the package without a name. It does no harm, and can be deleted
there.

## Settings on GitHub

The workflows rely on these settings of the repository, which are not in its files:

- **Pull requests**: only squash merging, with the title of the pull request as the message.
- **A ruleset for `main`**: changes only by pull request, and the checks `passed` and `title` are required.
- **A ruleset for the tags `v*`**: only maintainers can create them, and nobody can move or delete them.
- **Actions**: workflows of outside contributors need approval.
- **Security**: private vulnerability reporting is on. [SECURITY.md](../SECURITY.md) and the
  [code of conduct](../CODE_OF_CONDUCT.md) lead there.

After the very first release, the package is still private. Make it public in its settings, then check while
signed out that it can be installed and has both architectures:

```sh
docker logout ghcr.io
docker buildx imagetools inspect ghcr.io/davidsarkany/dfs:1.0.0
```
