# Contributing to DFS

Thank you for helping! Everybody here is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).

- **A vulnerability**: report it [in private](SECURITY.md), never in an issue.
- **A bug**: open an issue with the form. If you can fix it, a pull request is welcome right away.
- **A new feature**: open an issue first and wait until it is accepted. DFS is meant to stay small, so a good
  idea can still be the wrong one for it.

## Pull requests

1. Fork the repository and make a branch from `main`.
2. Change one thing. Two independent changes are two pull requests.
3. Add tests, and bring the README, `docs/` and [CHANGELOG.md](CHANGELOG.md) up to date.
4. [Run the tests](#run-the-tests), and open the pull request. CI has to pass before it is merged.

The program and the tests of it as a whole are in [cmd/dfs](cmd/dfs), and its parts in [internal](internal).

Some documents to know:

- [GLOSSARY.md](GLOSSARY.md) has the terms. Use them in code, texts and issues.
- [docs/adr](docs/adr) has the decisions. If you want to change one, open an issue.
- [DESIGN.md](DESIGN.md) describes the interface. Read it before you change a page, and change it together with
  the stylesheet.

The project is written in English. The interface is also there in Hungarian: every text needs both, in
`internal/server/language.go`. If you do not speak Hungarian, say so in the pull request.

Contributions are under the [license](LICENSE) of the project. There is no separate agreement to sign.

### Commit messages

They follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/):

```
<type>(<optional scope>): <what the commit does>

fix(uploads): keep the maximum number of downloads
feat(api)!: rename the field for the expiry
```

| Type | For |
| --- | --- |
| `feat` | something new for those who use or run DFS |
| `fix` | a corrected mistake |
| `docs` | documentation only |
| `test` | tests only |
| `perf` | the same, but faster or with less memory |
| `refactor`, `style` | code that does the same as before |
| `build`, `ci` | dependencies and the image, or the workflows |
| `chore`, `revert` | anything else, or a commit taken back |

A `!` before the colon means that somebody has to do something when upgrading. Explain it in the text, after
`BREAKING CHANGE:`.

A pull request becomes one commit on `main`, with its title as the message. So the title has to follow this, and
CI checks it.

### Use of AI

You may use AI tools. Say in the pull request what for, and send only what you have read, understood and tested
yourself.

## Dependencies

DFS has few dependencies on purpose. Please propose a new one in an issue first. After a change, bring the
list of licenses up to date:

```sh
docker run --rm -v "$PWD:/src" -w /src -v dfs-gomod:/go/pkg/mod golang:1.27.5-bookworm \
  sh scripts/third-party-notices.sh > THIRD_PARTY_NOTICES
```

A new version of Go has to be the same everywhere. `sh scripts/check-versions.sh` says where it is not, and CI
runs that too.

`modernc.org/libc` and `modernc.org/memory` must be the versions that `modernc.org/sqlite` asks for, so do not
update them alone.

## Run the tests

The program is for Linux: it does not build natively on Windows. Everything runs in the Go image, so Go
does not have to be installed. In Git Bash on Windows, put `MSYS_NO_PATHCONV=1` in front:

```sh
docker run --rm -v "$PWD:/src" -w /src -v dfs-gomod:/go/pkg/mod \
  -v dfs-gobuild:/root/.cache/go-build golang:1.27.5-bookworm go test -race ./...
```

CI runs the same tests for every pull request and on `main`, see [ci.yml](.github/workflows/ci.yml). It
divides them between two jobs that run at the same time, with
[scripts/testpart](scripts/testpart/main.go), and checks that each test has run once. There, a skipped test
counts as a failure.

The scripts for [releases](docs/releasing.md) are in [scripts](scripts). This tests them against an empty
registry of their own:

```sh
docker network create dfs-test
docker run -d --name dfs-test-registry --network dfs-test -e REGISTRY_STORAGE_DELETE_ENABLED=true \
  registry:3.1.5
docker run --rm --network dfs-test -v "$PWD:/src:ro" -w /src --entrypoint sh \
  ghcr.io/regclient/regctl:v0.12.1-alpine@sha256:bf2e879cfff70af635d958c9ad7b7026453f7316545dc358a05715fe9d47c017 \
  scripts/test-release.sh dfs-test-registry:5000
docker rm -f -v dfs-test-registry
docker network rm dfs-test
```

And this tries an image like CI does, on this machine. It has a volume of
its own and does not touch a DFS that is installed here:

```sh
docker build -t dfs:trial .
sh scripts/try-image.sh dfs:trial dev amd64
```

On an Arm machine, the last argument is `arm64`.

### Browser tests

What only a browser can prove is tested with [Playwright](https://playwright.dev), in Chromium, Firefox
and WebKit: what the pages make of the answers of the server, the texts in both languages, what
happens to what somebody has entered, and uploads that are interrupted. This needs nothing but
Docker, and works on Linux and in Git Bash on Windows:

```sh
sh scripts/browser-tests.sh
```

Everything after that goes to `playwright test`, so this runs one browser, one file, or the tests
with some words in their name:

```sh
sh scripts/browser-tests.sh --project=firefox
sh scripts/browser-tests.sh tests/files.spec.js
sh scripts/browser-tests.sh --project=webkit -g "asks first"
```

CI runs them for every pull request and before each release, one job for each browser.

- **The tests** are in [browser/tests](browser/tests), and what they share is in
  [browser/support](browser/support). DFS itself needs no npm: Playwright and its version are only for
  the container of the tests.
- **Each test has a server of its own**, the real program with a data directory of its own, so tests
  do not depend on each other. They wait for what they expect and never for some time. If something
  has to happen at a certain moment, they hold a request back.
- **There are no retries.** A test that fails now and then has to be corrected.
- **After a failure**, `browser/test-results` has a picture, the log of the server and a trace with every
  step of the test. In CI, it is kept for a week as an artifact of the job.
  [trace.playwright.dev](https://trace.playwright.dev) shows a trace. It stays in your browser.
- **Every test also fails** if a page causes an error in the console, breaks the content security
  policy or loads something from another server.
- **A new version of Playwright** has to be the same in `browser/package.json` with its lock file,
  `browser/Dockerfile` and `.github/workflows/ci.yml`, because the browsers in the image belong to it. CI checks
  that.

### Acceptance test

This uploads and downloads a file of 10 GB through a real Nginx with
[docs/nginx.conf](docs/nginx.conf), and measures the memory of the server. It runs by itself for each
[release](docs/releasing.md), and with 200 MB for every pull request. You can also run it by hand whenever you want to. It needs
nothing but Docker with its Compose plugin, version 2.19.0 or newer, and works on Linux and in Git
Bash on Windows:

```sh
sh scripts/acceptance.sh
```

In each direction, it cuts the connection 5 times and kills the server twice, always in the middle
of a transfer. It passes only if

- every interruption has hit a running transfer, nothing that the server had confirmed was lost, and
  the transfer went on from there,
- the downloaded content has the right SHA-256,
- no server process has ever used more than 100,000,000 bytes of memory, not counting the disk
  cache of the operating system.

The last line says whether it has passed, and so does the exit status. For a quick trial, which takes
less than a minute once the images are there, use a small size. 200 MB is the least:

```sh
sh scripts/acceptance.sh --size 200MB
```

- **The positions** of the interruptions are random. The first line has the seed, and
  `--seed <seed>` repeats the same content and the same positions.
- **The image** is built from this source. `--image <image>` tests another one.
- **It needs** 11 GB of free disk, 1 GB more than the size, and the full size takes about 2 minutes on a
  desktop computer with an SSD. The content is made and checked on
  the way, so it is on the disk only once, in the data of the server. If there is not enough space
  where Docker keeps volumes, the test does not start. On Windows, it also looks at the disk outside
  of Docker Desktop, unless the data of Docker Desktop has been moved.
- **It removes** its containers, networks, volumes and images, also after an error or Ctrl+C. The
  images of Nginx and Go and the build cache stay. An image given with `--image` stays too.

The memory is the highest value since the start of the process, `VmHWM`, which the kernel itself
keeps. The test stops the process right before it kills it and reads the value then, so nothing is
missed between two measurements.
