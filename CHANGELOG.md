# Changelog

## Unreleased

- When several Snapshots are taken at the same time, one that has just been taken is no longer removed
  instead of the oldest one.
- A request to a page or link whose body does not arrive is ended after 10 seconds. It could keep a
  connection open without limit.
- Wrong passwords under "Change password" count like those for signing in: after 5 of them, the IP
  address has to wait 15 minutes for that User.
- A chunk of an Upload that brings no data for 10 minutes is ended, like an Upload in a single request.
  It could keep a connection open without limit. What had arrived before that chunk stays, and the
  Upload can go on.

## 1.0.0

First public release, under the GNU Affero General Public License, version 3.
