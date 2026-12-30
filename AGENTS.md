# Working on DFS

- Read [CONTRIBUTING.md](CONTRIBUTING.md): how to run the tests, commit messages (Conventional Commits) and pull
  requests.
- Use the terms of [GLOSSARY.md](GLOSSARY.md) in code, texts and commit messages.
- Read the decisions in [docs/adr](docs/adr) about the area you change. Do not go against one without saying so.
- Read [DESIGN.md](DESIGN.md) before any work on the interface, and change it together with the stylesheet.
- Every text of the interface is needed in English and Hungarian, in `internal/server/language.go`.
- The program is for Linux. On other systems, run Go in Docker.
- A test that fails now and then has to be corrected, not repeated.
