# Changelog

## Unreleased

- A chunk of an Upload that brings no data for 10 minutes is ended, like an Upload in a single request.
  It could keep a connection open without limit. What had arrived before that chunk stays, and the
  Upload can go on.

## 1.0.0

First public release, under the GNU Affero General Public License, version 3.
