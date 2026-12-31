# DFS

A small self-hosted file sharing service. A few trusted people upload files and hand out links; anyone
with a link can download, without an account.

> [!WARNING]
> This software was made with AI, for personal use. It comes without any warranty. Look at the code and decide for
> yourself before you trust it with important or confidential files, and keep backups.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/files-dark.png">
  <img src="docs/images/files.png" alt="The start page: a field to drop files on, and the list of Files with their expiry and Downloads">
</picture>

| The settings of a File | What a Recipient sees |
| --- | --- |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/file-settings-dark.png"><img src="docs/images/file-settings.png" alt="The panel of a File, with its links, expiry and maximum number of Downloads"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/download-page-dark.png"><img src="docs/images/download-page.png" alt="The Download Page, with the name and size of the File and a button"></picture> |

## Features

- **Uploads that survive**: large files arrive in checked chunks and go on after a broken connection or a
  restart.
- **Links with limits**: a Download Password, an expiry date and a maximum number of Downloads.
- **Users and Admins**: Admins manage Users and Files, and can limit storage, file size and expiry.
- **API Keys**: scripts can upload and manage Files too, see [docs/api.md](docs/api.md).
- **Easy to run**: one small image for amd64 and arm64, SQLite inside, no other service. Backup, restore and
  upgrades are [described](#backup-restore-and-upgrade) and tested.
- **English and Hungarian**, light and dark, on phones and large screens.

Terms are defined in [GLOSSARY.md](GLOSSARY.md), decisions in [docs/adr](docs/adr).

## Install

This needs a Linux machine with Docker and its Compose plugin, and a proxy in front of DFS that
terminates TLS, see [Behind Nginx](#behind-nginx). The image is for amd64 and arm64.

1. **Copy [docs/compose.yaml](docs/compose.yaml)** to a directory of its own on the server, for
   example as `/opt/dfs/compose.yaml`, and change two things in it: `DFS_BASE_URL`, and the
   version in `image`, if there is a newer one in the
   [list of releases](https://github.com/davidsarkany/dfs/releases).
2. **Start it and create the first User**, an Admin:

   ```sh
   cd /opt/dfs
   docker compose up -d --wait
   docker compose exec dfs /dfs create-admin <username>
   ```

Then sign in at the base URL. Further Users are created there, see [Users](#users). To try DFS
without a proxy, use `DFS_BASE_URL: http://localhost:8080`.

All `docker compose` commands here and below have to run in the directory of `compose.yaml`. After
a change in that file, `docker compose up -d --wait` applies it. `docker compose down` removes the
container but keeps the data, which is in the volume `dfs-data`. **With `--volumes`, it deletes all
data.**

The container runs as user 65532, without root rights, and can write only to `/data`. If you mount a
directory of the host as `/data` instead of the named volume, that user must own it. The directory
must be on a local disk, not on a network filesystem.

The log goes to standard output. `/-/health` answers `200` while the service
works; the image uses it for its own health check.

Uploading needs HTTPS, except on `localhost`: only there do browsers offer the
hash function that checks each part of a file. All pages for signed-in Users need
JavaScript. Recipients do not: the Download Page and Direct Links work without it.

### Building it yourself

In the directory of this source code, build the image under a name of your own:

```sh
docker build -t dfs:local .
```

In `compose.yaml` on the server, write `image: dfs:local`. Do not
leave out the `:local`: without it, the name means `dfs:latest`, and the specification of Compose says
that `latest` is always fetched from a registry. The image says that its version is `dev`. Everything
else is the same, except for [upgrading](#upgrading-and-going-back).

## Settings

They are environment variables. [docs/compose.yaml](docs/compose.yaml) has all of them: remove the
`#` in front of a setting to change it.

| Variable | Default | Meaning |
| --- | --- | --- |
| `DFS_BASE_URL` | required | Scheme and host name under which browsers reach the service. Sub-paths are not supported. With `https`, the sign-in cookie is only sent over HTTPS. |
| `DFS_LISTEN` | `:8080` | Address and port to listen on. |
| `DFS_DATA_DIR` | `/data` | Directory for everything the service stores. |
| `DFS_MAX_FILE_SIZE` | `10GB` | Largest file that can be uploaded, by anybody. An Upload that has already started can go on after it was lowered. |
| `DFS_USER_MAX_STORAGE` | none | How much a new User can store, see [User Limits](#user-limits). This and the next two are **only for new accounts**: a change does not affect accounts that exist. |
| `DFS_USER_MAX_FILE_SIZE` | none | The largest File of a new User. Must not be larger than `DFS_MAX_FILE_SIZE`. |
| `DFS_USER_MAX_EXPIRY_DAYS` | none | The longest expiry that a new User can choose, in days from 1 to 36500. |
| `DFS_CHUNK_SIZE` | `16MB` | How much of a file the browser sends in one request. The browser keeps that much in memory. |
| `DFS_MIN_FREE_SPACE` | `5GB` | An Upload is refused if it would leave less than this free on the disk. `0B` turns the reserve off. |
| `DFS_UPLOAD_TTL` | `24h` | An unfinished Upload is removed this long after its last received chunk. Written like `24h` or `90m`. |
| `DFS_ID_LENGTH` | `8` | Length of the IDs in links, from 4 to 64. A change affects new Files only; old links keep working. |
| `DFS_DEFAULT_EXPIRY_DAYS` | none | The days until expiry that are entered for new uploads, from 1 to 36500. Users can change or remove them. Files that exist are not affected. If the [User Limits](#user-limits) of somebody only allow fewer days, those are entered for them. |
| `DFS_DEFAULT_MAX_DOWNLOADS` | none | The same for the maximum number of Downloads, from 1 to 1000000000. |
| `DFS_EXPIRED_FILE_TTL` | `168h` | An Expired File is removed for good once it has been expired for this long, see [File Limits](#file-limits). Written like `168h` or `90m`. With `0`, only the Download Window matters. |
| `DFS_DOWNLOAD_PASSWORD_MIN_LENGTH` | `8` | The shortest [Download Password](#download-password) that can be set, in characters, from 4 to 128. A change does not affect passwords that exist. |
| `DFS_TRUSTED_PROXIES` | empty | Proxies whose `X-Forwarded-For` is believed: IP addresses and networks like `172.18.0.0/16`, separated by commas. See [Behind Nginx](#behind-nginx). |
| `DFS_LINK_MAX_MISSES` | `100` | After this many requests for links that do not exist, an IP address has to wait. From 1 to 100000. |
| `DFS_LINK_WAIT` | `10m` | The period in which they are counted, and how long the wait is. |
| `DFS_MAX_SIGN_INS` | `50` | How many sign-ins are handled at the same time. Any more are asked to try again. |
| `DFS_LOG_RECIPIENT_IP` | `false` | With `true`, the log says which IP address has opened which link, also with a wrong Download Password, and names the source in the warning about a proxy that is not trusted. Otherwise, the log has neither. |
| `DFS_LOG_SIGN_IN_IP` | `false` | With `true`, the log has a line with the IP address for each attempt to sign in, see [Protection against guessing](#protection-against-guessing). |

Sizes are whole numbers with a unit: `B`, `KB`, `MB`, `GB` or `TB`. Units are
powers of 1024, as in Nginx.

**Short IDs can be guessed.** Whoever guesses the ID of a File can download it,
unless it has a [Download Password](#download-password) or has expired. There are 62
possible characters, so an ID of length 4 is one of only 15 million: with 100 Files,
one in 150,000 guesses is right. With the default length of 8, it is one in 2 trillion.
Do not go below that for anything private.

## Behind Nginx

[docs/nginx.conf](docs/nginx.conf) is a complete example. Change the name, the
certificate and, if necessary, the address in `proxy_pass`. Uploads arrive under
`/api/v1/`, where Nginx must not limit the size of requests: DFS does that itself. A script
can send a whole file in one request, so do not limit how long that may take. The
buffering must stay off, or Nginx collects large files in temporary files on its own
disk. It has been tested with Nginx 1.29.8 and HTTP/1.1. HTTP/2 has not been tested.

**Tell DFS the address of the proxy.** By default, no proxy is trusted. Then all
visitors seem to have the address of the proxy, and one of them can lock out all
others. DFS notices that and warns in the log. Admins also see the warning on the
pages for managing Files and Users and on the page to change their password, but not on
the Download Page or where there is only a message. It stays until 24 hours after the last
such request or a restart. So the easiest way is:

1. Start DFS without `DFS_TRUSTED_PROXIES` and open it through Nginx.
2. Sign in as an Admin. The warning on the page says which address the proxy has, as
   DFS sees it. It does not name a public address, because that could be a visitor's.
   The log names the address, of either kind, only with `DFS_LOG_RECIPIENT_IP=true`.
3. Start DFS again with that address in `DFS_TRUSTED_PROXIES`.

With Docker, this is usually not `127.0.0.1`:

- If Nginx runs on the host and reaches DFS through a published port, it is the
  gateway of the container's network, often `172.18.0.1`. This shows it:
  `docker inspect "$(docker compose ps -q dfs)" -f '{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}'`.
  It can change after `docker compose down`, which also removes the network.
- If Nginx runs in a container on the same network, it is the address of that
  container. It can change, so give the network a fixed range with
  `docker network create --subnet 172.30.5.0/24 <name>` and trust that range, if
  nothing else is in the network.

**Do not trust more than necessary.** Whoever has a trusted address and reaches DFS
directly can claim to have any address, and so get around all waits. So publish
the port of DFS only on `127.0.0.1`, as above, and do not trust networks in which
visitors are. If there are several proxies in a row, trust all of them; each must add
the address it sees to `X-Forwarded-For` (in Nginx, `$proxy_add_x_forwarded_for`
instead of `$remote_addr` in all but the first).

`DFS_LOG_RECIPIENT_IP` and `DFS_LOG_SIGN_IN_IP` are only about the log of DFS. Nginx has a log of its own,
`access_log`, which usually has the addresses of all visitors.

**With a configuration of your own**, take over the `log_format` from the example too. The
usual formats of Nginx have `$remote_user`, the username that somebody has given to a
Direct Link. DFS does not need it, but people sometimes enter the Download Password there.

## Protection against guessing

- After 5 wrong passwords for a User within 15 minutes, that IP address has to wait 15
  minutes for that User, even with the right password. Everybody else can go on. The
  present password under "Change password" counts too, together with those for signing in. A
  successful sign-in or change of the password starts the count again.
- After 5 wrong [Download Passwords](#download-password) for a File within 15 minutes, on
  its Download Page and its Direct Link together, that IP address has to wait 15 minutes
  for that File, in the same way. A browser that has already given the right password goes
  on. This has nothing to do with signing in: whoever has to wait for one can do the other.
- After `DFS_LINK_MAX_MISSES` requests for links that do not exist, that IP address
  cannot open any link for `DFS_LINK_WAIT`. Links of Expired Files count too, because
  nobody shall be able to tell the two apart. Running downloads, signing in and
  everything else go on, and signed-in Users are not affected.

Trying again does not make a wait longer. IPv6 addresses count together if their
first 64 bits are the same. All this is only in memory, so a restart ends all waits.
If wrong passwords for more than 100 different usernames come from one address, all
further usernames count as one for that address. A success does not start
this shared count again. The same goes for Download Passwords of more than 100 Files.

With `DFS_LOG_SIGN_IN_IP=true`, the log has a line for each attempt to sign in, which
tools like fail2ban can read:

```
time=2026-12-25T16:00:00.000Z level=INFO msg="sign-in attempt" address=192.0.2.1 result=wrong-password
time=2026-12-25T16:00:05.000Z level=INFO msg="sign-in attempt" address=192.0.2.1 result=refused
time=2026-12-25T16:20:00.000Z level=INFO msg="sign-in attempt" address=192.0.2.1 result=successful user=david
time=2026-12-25T16:25:00.000Z level=INFO msg="sign-in attempt" address=192.0.2.7 result=disabled user=eve
```

`refused` means that the address has to wait. An unknown username is logged as
`wrong-password`. `disabled` means that a Disabled User has given the right password. That
is not a wrong password and starts the count of wrong ones again, so fail2ban should not
count it. A wrong password for a Disabled User is a `wrong-password` like any other. The
username is only there if the password was right, because people sometimes enter their
password in its place. Attempts beyond
`DFS_MAX_SIGN_INS`, forms that cannot be read and internal errors get no such line.

## Users

There are ordinary Users and Admins. Everybody manages their own Files. An Admin can also
manage every User and every File. "Users" at the top of the page is only there for Admins
and lists all Users, with their role, their state, and the number and size of their Files
and unfinished Uploads.

**Creating a User.** An Admin chooses the username, the password and the role. "Generate
password" makes a random password. DFS does not send it to anybody and nobody can read it
again, so copy it before you send the form, and pass it on. The User can change it after
signing in. The username cannot be changed.

**Files of others.** An Admin can change the File Limits and the Download Password of any
File, and delete it. Of unfinished Uploads, an Admin only sees the number and the size. When
an Admin opens the link of a File that belongs to somebody else, they are a Recipient like
everybody: they are asked for the Download Password, and the Download counts.

**Setting a new password** signs the User out everywhere. It does not enable a Disabled
User. Their [API Keys](#api-keys) stay valid. Only the User can see and revoke those; to stop
them, disable the User.

**The role** can be changed at any time and applies at once, also in windows that are open.

**Disabling a User** signs them out everywhere, and they cannot sign in any more. Their [API
Keys](#api-keys) stop working until the User is enabled again. With the
right password, the sign-in page tells them why. Running uploads are cut. What has arrived
stays until `DFS_UPLOAD_TTL` has passed: if the User is enabled again before that, they can
sign in and continue. **Their Files stay available:** links keep working, and running
downloads go on. To stop that, delete the Files or the User.

**Deleting a User** also deletes their Files, unfinished Uploads and API Keys, for good. All their
links stop working and running transfers are cut. The page shows beforehand how much that
is. If the number of Files has changed meanwhile, it asks again. The username can be used
again after that, but the new User has nothing to do with the old one. On a completely full
disk, deleting a User can fail, just like deleting a File.

**Admins cannot disable or delete themselves or make themselves an ordinary User.** Another
Admin has to do that. So there is always an Admin who can sign in. They change their own
password under "Change password", where the present one is needed. An Admin who has
forgotten it can use `reset-password`, see [Commands](#commands).

### User Limits

An Admin can limit what a User can use, on the page of that User. Each limit is separate, and
an empty field means no limit:

- **Storage** is for all their Files and unfinished Uploads together. Expired Files count
  until they are removed, and an unfinished Upload counts with its full size from its start.
- **The largest File.** `DFS_MAX_FILE_SIZE` applies as well, so it cannot be set higher than
  that. If the server maximum is lowered later, the smaller one counts.
- **The longest expiry**, in days. Such a User must choose an expiry for every File, see
  [File Limits](#file-limits).

**Changing them deletes nothing.** New limits apply at once, but only to what comes next.
Files stay as they are, and Uploads that have started can finish. Whoever has more than their
storage allows cannot start another Upload until they have deleted enough.

**They do not apply to Admins.** An Admin can have User Limits too, but they only count once
the Admin becomes an ordinary User. A User who becomes an Admin keeps theirs in the same way.
Admins cannot change their own; another Admin has to do that.

**New accounts** start with what `DFS_USER_MAX_STORAGE`, `DFS_USER_MAX_FILE_SIZE` and
`DFS_USER_MAX_EXPIRY_DAYS` say, also Admins and the first one. After that, only an Admin
changes them: other values in the environment are for accounts that are created later. Accounts
from before DFS had User Limits have none.

Users see on the start page how much of their storage they use, and their limits. Uploads count
there as soon as they have started.

## Start page

At the top is the field for uploads: drop files there or choose them, and the first upload
starts at once. One line in the field says which expiry, maximum of Downloads and Download
Password new files get, and opens the fields to change them. They open by themselves if
something in them has to be corrected. Below are the uploads and the Files.

The list of Files says how much time is left until a File expires. The exact time is
below that, in the time zone of the browser. The titles "Size" and "Uploaded" sort the
list. The name leads to the Download Page.

**Settings** opens a panel for one File, with both links, the time of the last Download,
the [File Limits](#file-limits), the [Download Password](#download-password) and the
deletion. Uploads go on behind it. "Save changes" saves only what was changed, the
Download Password first. If only that could be saved, the panel stays open and says so,
and saving again sends only the rest. Right before saving, the page asks the server for
the current settings, so what another window has changed meanwhile stays, unless you
have changed it too. If you change only the expiry or only the maximum number of
Downloads, the other one always stays as it is at the moment of saving. Another change in
the short moment between asking and saving is not noticed: if it is to a setting that you
are changing too, yours overwrites it, and a Download Password can have been removed. The
close button, Escape and "Back" in the browser close the panel. It
asks first if something is not saved. Admins have the same list and panel for the Files
of others.

## Uploads

Files are sent one after another, each in chunks. A chunk carries its SHA-256 and
counts only if it has arrived intact and is safely on disk.

**Interruptions.** If the server cannot be reached, the browser tries again after
1, 2, 4, 8, 16 and then every 30 seconds, for as long as the page is open. It asks
the server where to go on. If requests fail 8 times in a row without any
progress although the server can be reached, the next file has its turn, and the
Upload can be continued with a button. After the page was closed, choose the same
file again. It is the same if its name, size and modification time are. If they are
but the content is not, the File becomes a mix of both, so do not change files that
way. If the same file is uploaded in two windows, the one that came last goes on and
the other one stops.

**Space.** An Upload reserves its full size when it starts, and until it is
finished or removed. `DFS_MIN_FREE_SPACE` is only checked at that moment: other
programs can use up the reserve, and running Uploads still go on. If the disk
fills up, the Upload stops, keeps what has arrived, and can be continued once there
is space. On a completely full disk even deleting a File can fail, because the
database needs a little space too; then make some room outside of DFS first.

**Discarding.** The list of uploads above the Files also has the unfinished Uploads that
this page is not sending, below its own, with the time when they will be removed. A file
that was chosen again takes over its Upload when the server has answered its start;
until then, both are in the list. "Discard" ends an Upload at once, even while a chunk
is arriving, and frees its space. A window that is sending it stops and does not start
it again by itself; "Continue", or choosing the file again, does. If the last chunk was
faster, the Upload is already a File and stays. Discarding fails on a completely full
disk, just like deleting a File. If the server is killed at that moment, the Upload is
either gone after the next start, or still there in full because it had not been
discarded yet.

**Abandoned Uploads** are removed after `DFS_UPLOAD_TTL`, but not while a chunk is
arriving. The time during which the server is stopped counts too. After a
[restore](#restoring), none is removed for 24 hours.

## API Keys

With an API Key, a script can upload and manage the Files of its User. This uploads one with a
single command:

```sh
curl -T big.iso -H "Authorization: Bearer $KEY" https://files.example.com/api/v1/upload/
```

[docs/api.md](docs/api.md) describes everything that is possible, with examples, and has a
script that can continue after an interruption.

Every User manages their own keys under "API Keys" at the top of the page. A key is shown only
once, when it is created: DFS only stores a hash of it. The list says when each was created and
last used, to about 5 minutes. A User can have 50.

- A key can upload, list, change and delete its User's own Files, handle their Uploads, and read
  what they have used of their storage. It can do nothing else. A key of an Admin does not reach
  the Files of others or the Users.
- The [User Limits](#user-limits) and all other rules are the same as on the page.
- It is valid until it is revoked, even if the password of the User changes. Revoking it cuts the
  uploads that are running with it. What a single request has sent is removed then, but an Upload
  in chunks can be continued with another key or on the page.
- Nobody has to wait because of a wrong key: a key is far too long to be guessed.

## Links

| Link | Leads to |
| --- | --- |
| `/{id}/{filename}` | The Download Page, which shows the kind, name and size, and asks for the [Download Password](#download-password) if there is one. Its button leads to the content. |
| `/d/{id}/{filename}` | The Direct Link, which returns the content. Interrupted downloads can be resumed, for example with `curl -C -`. |

Only the ID counts. A wrong or missing filename redirects to the correct link.

## File Limits

A File can have an expiry, a maximum number of Downloads, both or neither. They can be
entered in the field for uploads, for all files that are chosen after that, and changed
later for each File in its settings.

- **Expiry** is given in whole days of exactly 24 hours. They count from the end of the
  Upload, or from the moment of a later change.
- **The maximum** includes all Downloads so far: after 3 Downloads, a maximum of 5
  leaves 2.
- If the same file is chosen again to continue its Upload, the File Limits that are
  entered at that moment replace the earlier ones, also if they are empty. "Continue"
  leaves them as they are, also if another window has chosen others meanwhile. The page
  shows which ones an Upload has.

**If the [User Limits](#user-limits) limit the expiry**, an expiry must be chosen for every
Upload. If the limit has been lowered by the end of the Upload, the expiry is shortened to it.
Later, the Owner can choose any time up to the longest expiry, counted from the end of the
Upload and not from the change, so they cannot extend a File again and again. The expiry that
a File has can always be kept, also if it is later than that or never. Once the longest expiry
has passed, the Owner can only keep it, and only an Admin can give the File more time. If the
File has expired just because of its maximum of Downloads, the Owner can still revive it, by
keeping the expiry and raising the maximum. Admins are not limited, neither for their own
Files nor for those of others.

**An Expired File** looks to others like a File that never existed. Its Owner still sees
it in the list, can download it, and can revive it by changing the File Limits, as far as
their User Limits allow a new expiry. After
`DFS_EXPIRED_FILE_TTL` it is removed for good, but not while a Download Window is open.
If it is being downloaded, it usually stays until the next time. If that download has
only just begun, the File can be removed even so; then the download can still finish, but
not be resumed. DFS looks for such Files when it starts and then every hour,
so it can take an hour longer than the list says. A change that leaves it expired does
not give it more time. After a [restore](#restoring), none is removed for 24 hours.

**What counts as a Download.** A Download counts once, when the server begins to send
content. It opens a Download Window of 24 hours, in which the same Recipient can resume,
try again and fetch parts in parallel without being counted again, even if the File has
expired meanwhile. Not counted are: opening the Download Page, `HEAD` requests, answers
without content, and the Owner's own downloads while signed in. Those of an Admin who is
not the Owner do count.

**Who counts as the same Recipient:**

- The button on the Download Page gives the browser a random identifier in a cookie, for
  this File only. It lasts as long as the window.
- Without that cookie, as with `curl` on a Direct Link, it is the IP address. IPv6
  addresses count together if their first 64 bits are the same.

That cannot be exact, so know the limits:

- On a Direct Link, all people behind the same IP address count as one Recipient. If
  DFS does not know the address of the proxy, that is everybody, see
  [Behind Nginx](#behind-nginx).
- Whoever changes their IP address, uses another browser or deletes the cookie counts
  again. So does somebody who first uses the Direct Link and then the button, or who
  presses the button for the first time in two tabs at the same moment.
- A download that is broken off at once has counted, because the server cannot see what
  has arrived. It can be tried again within the window.
- The maximum limits how often a File is handed out, not who gets it. It does not stop
  anybody from passing the content on.
- On a completely full disk, nothing can be counted, so no new Download can start.

**IP addresses are not stored.** The database only has a keyed hash of them, which is
different for each File and is deleted once the window has ended. The key is in a file of
its own, `fingerprint.key`: with it, somebody could try all addresses. So leave that
file out of [backups](#what-to-copy). If it is missing, the server makes a new one, and Recipients
with an open window count again. Browsers are asked for Download Passwords again.

## Download Password

A File can have a Download Password. It controls who can download the File through DFS. **It
does not encrypt the File**: whoever can read the data directory can read the content.

**Setting it.** What is entered in the field for uploads applies to all files that are
chosen after that. The settings of a File are the place to set, change or remove it
later. "Generate password" makes a random one of 16 characters, or more if
`DFS_DOWNLOAD_PASSWORD_MIN_LENGTH` is higher. DFS only stores an Argon2id hash, so
nobody can read the password again: copy it before you close the settings or leave the
page. The list only says that there is one.

- If the same file is chosen again to continue its Upload while the field is empty, the
  earlier password stays, unlike the File Limits. If there is something in the field, that
  replaces it.
- If the Upload has been discarded in another window, and perhaps started again without a
  password, "Continue" protects it again with the password from before. If this window does
  not know that, it says so and does not go on. Choose the file again then, with a password.
- Files wait if the password, the expiry or the maximum of Downloads cannot be used when they
  are chosen. They never start by themselves: "Upload the waiting files" starts them with what
  is entered then. So does choosing another file, if everything can be used. If an Upload of
  the same file is already in the list of that window, it stops and continues only then.
- If a password was entered for files that wait and the field is empty now, they start only
  with "Upload without password". Files that are chosen then wait too.
- A new password applies at once, even if it is the same as before. Downloads that are
  running can finish, but every new request needs the new password, also to resume.
- After the password has been removed, everybody who has a link can download the File,
  unless it has expired.

**Downloading in a browser.** The Download Page shows what the File is and asks for the
password. After that, the browser can download this File for 24 hours without being asked
again. A Download that it has started in that time can be resumed until the end of its
Download Window. The Owner is never asked while signed in. All other Users are, also Admins.

**Downloading with a program.** The Direct Link takes the password through HTTP Basic
authentication. The username does not matter and can be empty. If only a username is given,
curl asks for the password, so that it does not get into the history of the shell or the
list of processes:

```sh
curl -u dfs -o <filename> https://files.example.com/d/<id>/<filename>
```

With `-u :<password>`, curl does not ask. To resume, run it again with `-C -`. Every request
needs the password, also while a Download Window is open. A browser that opens the Direct
Link shows a dialog of its own. Characters beyond ASCII must be sent as UTF-8.

A request without a password is not a wrong attempt. For wrong ones, see [Protection against
guessing](#protection-against-guessing). No more than 50 passwords are checked at the same
time. Any more requests get `503` and should try again after a few seconds.

With `DFS_LOG_RECIPIENT_IP=true`, the log has a line for each wrong attempt with
`result=wrong-password`, and `result=refused` if the address has to wait, but never what was
entered.

## Data directory

Only one server at a time can use a data directory. A second one refuses to start,
so stop the old container before you start a new one. The [commands](#commands) can run
next to the server, except for restoring.

| Path | Content |
| --- | --- |
| `server.lock` | Locked by the running server. The file always stays there; it does not have to be removed after a crash. |
| `database.lock` | Locked by everybody who uses the database, so that nobody replaces or upgrades it meanwhile. It always stays there too. |
| `dfs.db`, `dfs.db-wal`, `dfs.db-shm` | The SQLite database with all records. The three belong together: never copy, replace or delete one of them, also not by hand for a backup. |
| `snapshots/` | The [Snapshots](#backup-restore-and-upgrade) of the database. |
| `restored-at` | When a Snapshot was last restored. For 24 hours after that, nothing is removed by itself. |
| `dfs.db.scratch` | Only while a Snapshot is being taken, or after that was interrupted. It still has sign-ins and Download Windows, so it is not in `snapshots/`. The next Snapshot or the next start of the server removes it. |
| `dfs.db.new`, `dfs.db.restore` | Only while a Snapshot is being restored, or after that was interrupted. The next start of the server tidies up. |
| `dfs.db.damaged-…` | A database that was damaged when another one took its place, see [Restoring](#restoring). DFS never deletes it. |
| `fingerprint.key` | The secret for recognising Recipients, see [File Limits](#file-limits), and browsers that have given a [Download Password](#download-password). Leave it out of backups. |
| `content/` | The content of Files and Uploads, under random names. Only the database knows which File they belong to. |

## Backup, restore and upgrade

A **Snapshot** is a consistent copy of the database. DFS takes them by itself, into
`snapshots/` in the data directory:

| Kind | When |
| --- | --- |
| `daily` | While the server runs, when the last one is 24 hours old. If it fails, for example because the disk is full, the log says so and the server tries again an hour later. |
| `on-demand` | With `dfs snapshot`. |
| `before-migration` | Before a newer version of DFS changes the database. |
| `before-restore` | Before a Snapshot takes the place of the database. |

The last 7 of each kind are kept. Each one is checked, and if it is damaged, it is not kept and
no older one is deleted. The name has the kind and the time in UTC, like
`daily-20261227-120000.db`. Other files in `snapshots/` are left alone.

A Snapshot `before-migration` has `.pending` behind its name until the upgrade has succeeded, and is
not in the list until then. If it turns out to be damaged or cannot be read, it stays like that, and
the log says so. A restore changes that to `.kept`, and DFS never touches the file again. To use
such a file, remove what is behind `.db`. No other file may have that name yet: if one has, put a
number like `-2` before `.db`.

**A Snapshot is not a backup.** It is on the same disk as the database, and the content of the
Files is not in it. If the disk fails, only a copy of `snapshots/` and `content/` somewhere else
helps. DFS does not make that copy.

### What to copy

Copy `snapshots/` first and `content/` after it. Then the content of every File in the newest
Snapshot is there, unless the File has been deleted meanwhile. The server can go on.

```sh
docker compose exec dfs /dfs snapshot
docker compose cp dfs:/data/snapshots - > dfs-snapshots.tar
docker compose cp dfs:/data/content - > dfs-content.tar
```

With `-`, this writes a tar archive, which keeps the owner of the files. If it stops with an
error because a File was deleted at that moment, run it again. For large amounts, use a tool that
copies only what is new, on the directory that
`docker volume inspect -f '{{.Mountpoint}}' dfs-data` names. The content of a File never changes.

Do not copy the rest of the data directory:

- `dfs.db`, `dfs.db-wal` and `dfs.db-shm` change while they are being copied, so the copy could be
  damaged. The Snapshots are there instead.
- `fingerprint.key` could tell who has downloaded something. The server makes a new one.
- `server.lock` and `database.lock` mean nothing elsewhere.

**Keep the copy secret.** Whoever has it can read the content of all Files. A Snapshot also has
the names of all Files, the usernames, and the hashes of passwords and API Keys. It does not say
who has downloaded something: neither Download Windows nor sign-ins are in it.

### Restoring

The server must be stopped, and the image has no shell. So another container runs the command, on
the same volume. Before the last command, which starts the server again, read
[the warning about Uploads](#check-the-snapshot-before-uploads-continue):

```sh
docker compose stop
docker compose run --rm dfs restore
docker compose run --rm dfs restore daily-20261227-120000.db
docker compose up -d --wait
```

The first `restore` lists the Snapshots, the second one restores one. It refuses while a server is
running, or if the Snapshot is damaged or from a newer version of DFS. If it is interrupted, also by
a power failure, there is either the old database or the Snapshot afterwards. If it was
interrupted near its end, the next start finishes it.

The present database becomes a Snapshot `before-restore` first, so a restore can be undone by
restoring that one. This brings back the database, but not content that was changed or deleted in
the meantime. If the present database is so damaged that there can be no Snapshot of it, it is kept
as it was, as `dfs.db.damaged-…` in the data directory. It can have sign-ins and Download Windows in it.
DFS never deletes it; do that once you do not need it any more.

**What was changed after the Snapshot is undone.** So look through this list afterwards:

- Everybody has to sign in again. A Recipient who continues a Download counts again.
- Passwords and Download Passwords are the ones from then. API Keys that were revoked since work
  again, and Users who were disabled or deleted since are there again and can sign in.
- Files that were deleted since are in the list again, but their content is gone: they are marked
  with "Content missing". You can delete them.
- Files that were uploaded since are not there any more. Only their content is left, see below.
- An unfinished Upload goes on where it was then, if its content is still there. If the content is
  gone, for example because the Upload was finished and its File deleted since, the page only
  notices when it tries to continue: it says that the upload no longer exists, and the server
  removes it. After that, "Continue" or choosing the file again starts it from the beginning. If
  it had a Download Password that the page does not know, the page asks to choose the file again and
  to enter one.
- DFS does not know the IDs any more that it has given out since. So in theory, an old link could
  lead to a new File one day.

For **24 hours after a restore**, the server does not remove Expired Files or abandoned Uploads by
itself because of their age. This pause is only about automatic removal. What somebody deletes or
discards is still removed at once, and Uploads that continue still write to their content. So even
within the 24 hours, restoring another Snapshot does not always bring everything back.

#### Check the Snapshot before Uploads continue

**Make sure that it was the right Snapshot before you let anybody continue an Upload.** Until then,
keep Users and scripts away from DFS, for example with a rule in the proxy that lets only you in.
Signing everybody out is not enough: a script with an API Key can continue at once. Look at the
list of Files and at the Users, and if it was the wrong Snapshot, restore another one first.

The reason is that a Snapshot has only the database, while `content/` stays as it is. An Upload that
is unfinished in the Snapshot can have become a File since. If it continues, it writes to the
content of that File. Even a chunk that DFS rejects can have overwritten something, because DFS
checks its checksum only after writing it.

If you then undo the restore with the Snapshot `before-restore`, the File is back in the list, but
its content can be a different one. If the size is still right, DFS does not mark it with "Content
missing", and the log says nothing. To repair it, put the content back from a copy, see
[What to copy](#what-to-copy), or delete the File and upload it again.

### Content that does not match

When the server starts, it compares the database with `content/` and writes the differences into
the log. It looks at the existence and the size of the content, not at what is in it. It deletes
nothing because of that.

- **A Missing File** has a record, but its content is not there or has the wrong size. The log has
  its ID, for the first 20, and then how many there are. The list marks it with "Content missing".
  Its links show "Not available" to everybody, and count like others that lead to nothing, see
  [Protection against guessing](#protection-against-guessing). It takes up storage of its Owner
  until it is deleted. If you put the content back into `content/`, its links work as before at
  once, with its File Limits and its Download Password.
- **Content without a record** takes up space for nothing, usually after a restore. `clean-content`
  says how much that is, and deletes it with `--delete`. This works while the server is running:

  ```sh
  docker compose exec dfs /dfs clean-content
  docker compose exec dfs /dfs clean-content --delete
  ```

  Only names as DFS gives them are touched. Do this only once you are sure that it was the
  right Snapshot: a later one could still need that content.

**If there is no database, or an empty one, but there is content**, nobody creates a new one: all
content would have no record in it. The server does not start, and the commands refuse. Restore a
Snapshot, see [Restoring](#restoring). Only if you really want to start afresh, move or delete
`content/` first, or use a new volume. Files with other names than DFS gives them do not count.

### On a new machine

Only the files from [above](#what-to-copy) are necessary, and your `compose.yaml`. If it has
`external: true` for the volume, Compose does not create it. Do that first, with `docker volume create dfs-data`. If `compose.yaml` has another name for the volume, use
that one.

Then create the container, but do not start it yet. That also gives the volume the right owner:

```sh
docker compose create
docker compose cp - dfs:/data < dfs-snapshots.tar
docker compose cp - dfs:/data < dfs-content.tar
docker compose run --rm dfs restore
docker compose run --rm dfs restore on-demand-20261227-120000.db
docker compose up -d --wait
docker compose logs dfs
```

The log says whether content is missing. If you copy the files in another way, user 65532 must own
them.

If you start the server before the restore, it stops with an error, as long as the content is
there. It creates no database and leaves the content as it is. Without the content, it would begin
as a new installation; then the restore puts that database aside as `before-restore`.

### Upgrading and going back

Change the version in `compose.yaml`, for example from `1.0.0` to `1.1.0`. Then:

```sh
docker compose pull
docker compose up -d --wait
docker compose logs dfs
```

The line "server started" in the log says which version runs. There is no automatic upgrade: a
version stays until you change the number. A released version never changes, so the old number always
leads back to the old image.

If the new version needs another schema of the database, the server takes a Snapshot
`before-migration` and then upgrades the database, before it answers any request. The log names the
Snapshot. If one of the two fails, the server does not start, and the database is as before.
A command does the same if no server is running. While one is, it refuses instead.

An older version refuses to use a database that a newer one has upgraded, and does not change it.
To go back, restore the Snapshot from before the upgrade **with the old image**. What was changed
since the upgrade is undone, see [Restoring](#restoring):

```sh
docker compose stop
```

Now change the version in `compose.yaml` back to the old one, and go on with it:

```sh
docker compose run --rm dfs restore
docker compose run --rm dfs restore before-migration-20261227-120000.db
docker compose up -d --wait
```

If the upgrade has not changed the schema, there is no such Snapshot and none is needed: just change
the version back and run `docker compose up -d --wait`.

**If you [build the image yourself](#building-it-yourself)**, keep the old one under another name
before you build the new one. In the directory of the source code:

```sh
docker tag dfs:local dfs:before
docker build -t dfs:local .
```

Then, in the directory of `compose.yaml`, run `docker compose up -d --wait`, without `pull`. The way
back is as above, with `image: dfs:before`.

## Commands

| Command | Effect |
| --- | --- |
| `dfs` | Runs the server. |
| `dfs create-admin <username>` | Creates the first Admin. Refused if there already is an Admin. They get the [User Limits](#user-limits) for new accounts, which do not apply to an Admin. Admins create all other [Users](#users) in the browser. |
| `dfs reset-password <username>` | Sets a new password for a User and signs them out everywhere. It does not enable a Disabled User or revoke [API Keys](#api-keys). |
| `dfs snapshot` | Takes a [Snapshot](#backup-restore-and-upgrade) of the database and says its name. |
| `dfs restore` | Lists the Snapshots, the newest one first. |
| `dfs restore <name>` | Puts a Snapshot in the place of the database, see [Restoring](#restoring). Refused while a server is running. |
| `dfs clean-content` | Says how much content has no record in the database, see [Content that does not match](#content-that-does-not-match). With `--delete`, deletes it. |
| `dfs health` | Fails if the server on this machine is not healthy. |
| `dfs version` | Says which version this is, or `dev` if it was not built for a release. The log says it too when the server starts, but no page does. |

All commands except `dfs restore <name>` work while the server is running. If the database is from
an older version of DFS, see [Upgrading and going back](#upgrading-and-going-back). The first two ask
for the password on a terminal, and otherwise read one line from standard input:
`docker compose exec -T dfs /dfs reset-password <username> < password.txt`.

A username has 1 to 64 characters: English letters, digits, `.`, `_`, `-` and
`@`. Upper and lower case are the same. A password has 12 to 128 characters.

## Contributing

Bug reports, ideas and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) says how, and how to run
the tests. Please report vulnerabilities in private, see [SECURITY.md](SECURITY.md).

## License

Copyright (C) 2026 Dávid Sárkány

DFS is free software under the [GNU Affero General Public License](LICENSE), version 3 only. If you change it and
let others use it over a network, you have to offer them your source code. The licenses of the libraries in it
are in [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES).
