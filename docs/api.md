# DFS for scripts

Scripts can upload Files and manage them, through the same HTTP endpoints that the pages use.
All of them are below `/api/v1/`, and answers are JSON. Terms are defined in
[GLOSSARY.md](../GLOSSARY.md).

The examples are for bash, with `curl`. Some also use [`jq`](https://jqlang.org) to read JSON.
They begin with these two variables:

```sh
DFS=https://files.example.com/api/v1
read -rsp "API Key: " KEY
```

- [API Keys](#api-keys)
- [Upload a file in a single request](#upload-a-file-in-a-single-request)
- [Upload in chunks](#upload-in-chunks)
- [Manage Files](#manage-files)
- [Allowance](#allowance)
- [Errors](#errors)

## API Keys

Create one on the page "API Keys", which is linked at the top of every page once you are
signed in. The key is shown only once. It begins with `dfs_`. Every request has it in a header:

```sh
curl -H "Authorization: Bearer $KEY" "$DFS/files"
```

A key acts only on the Files and Uploads of its User. This is the same for an Admin: their
keys do not reach the Files of others. A key cannot change passwords, manage API Keys or
reach Users; those endpoints answer `403` and `not-with-key`.

A key is valid until it is revoked. It stops working while its User is disabled, and for good
when they are deleted. All this also cuts uploads that are running with it. Changing the password
does not affect keys. There can be 50 for each User, with names of up to 100 characters.

With this header, cookies do not count. The parameter `user`, which the pages send, is not
necessary. If it is there, it must be the ID of the key's User.

**Keep the key secret.** With `-H "Authorization: Bearer $KEY"`, others on the same computer may
see it in the list of processes. To avoid that, put the whole header into a file that only you
can read, and let `curl` read it from there:

```sh
(umask 077; echo "Authorization: Bearer $KEY" > ~/.dfs-key)
curl -H @"$HOME/.dfs-key" "$DFS/files"
```

## Upload a file in a single request

`PUT /api/v1/upload/{name}`

The body is the content. With `-T`, `curl` sends a file like this. If the address ends with `/`,
it adds the filename:

```sh
curl -T big.iso -H "Authorization: Bearer $KEY" "$DFS/upload/"
```

The answer is `201` with the new [File](#a-file). `link` leads to its Download Page, and
`direct_link` to the content:

```json
{
  "id": "Ab3dE6gh",
  "owner_id": 1,
  "name": "big.iso",
  "size": 734003200,
  "link": "https://files.example.com/Ab3dE6gh/big.iso",
  "direct_link": "https://files.example.com/d/Ab3dE6gh/big.iso",
  "uploaded_at": "2026-12-26T12:00:00Z",
  "downloads": 0
}
```

These can be in the query. Write the filename into the address then: not every version of `curl`
adds it if there is a query.

| Parameter | Meaning |
| --- | --- |
| `expiry_days` | Days until expiry, from 1 to 36500. They count from the end of the upload. |
| `max_downloads` | Maximum of Downloads, from 1 to 1000000000. |
| `sha256` | The SHA-256 of the content, in hexadecimal. If what arrives has another one, it does not become a File. |

If one of the first two is missing, the default of the server applies, as on the page. If it is
there but empty, as in `max_downloads=`, there is no limit. If your User Limits limit the expiry,
a default is shortened to that, but a longer or an empty `expiry_days` is refused. Unknown
parameters are refused too.

The Download Password goes into the header `Download-Password`, in UTF-8. It must not be in the
address, because those get into the logs of proxies.

```sh
read -rsp "Download Password: " PASSWORD
curl -T big.iso -H "Authorization: Bearer $KEY" -H "Download-Password: ${PASSWORD:?}" \
  "$DFS/upload/big.iso?expiry_days=7&max_downloads=3&sha256=$(sha256sum < big.iso | cut -d' ' -f1)"
```

- **An empty `$PASSWORD` would leave the File unprotected**, because `curl` does not send a header
  without a value. That is why the example has `:?`, which stops then. `has_password` in the
  answer says whether the File has one.
- HTTP removes spaces at both ends of a header. For a password that needs them, [set it
  later](#manage-files).

In an address that you write yourself, characters of the name like spaces, `%`, `#` and `?` must be
encoded. `jq` can do that. The name does not have to be that of the file:

```sh
NAME=$(jq -rn --arg name "Offer 100% (new)? #2.pdf" '$name | @uri')
curl -T offer.pdf -H "Authorization: Bearer $KEY" "$DFS/upload/$NAME"
```

**The size must be known from the start**, in the header `Content-Length`. `curl` does that for
files, but not for a pipe: it is refused with `411` and `length-required`. Write the output of a
program to a file first.

**A file arrives completely or not at all.** If the request is cut, or no data arrives for 10
minutes, nothing is kept, and it has to start again from the beginning. Behind a proxy, that has
limits of its own too. For large files on a bad connection, [upload in chunks](#upload-in-chunks).

While it runs, the file counts for your storage with its full size, but it is not in the list of
unfinished Uploads. If there was no answer, look into the [list](#manage-files) before you try
again: the same file sent twice becomes two Files.

`curl` waits up to a second for the permission to send larger files. So if the file cannot be
accepted, it often gets the answer before it has sent anything.

## Upload in chunks

The pages do it like this too. An Upload that was interrupted goes on where it stopped.

1. `POST /api/v1/uploads` starts an Upload, or finds the unfinished one of the same file. The
   answer has its `id`, a `claim`, and in `received` how many bytes the server already has.
2. `PUT /api/v1/uploads/{id}?offset=…&sha256=…&claim=…` sends the next chunk. It begins at
   `offset`, which must be the last `received`, and `sha256` is that of this chunk. The answer
   has the new `received`. A chunk can have up to `chunk_size` bytes, see [Allowance](#allowance).
3. The chunk that completes the file is answered with `file`, the new [File](#a-file). For an empty
   file, send one empty chunk.

This script does it. It needs `jq` and the GNU tools of Linux. Save it as `upload-in-chunks.sh`:

```bash
#!/bin/bash
# DFS=https://files.example.com/api/v1 KEY=dfs_... bash upload-in-chunks.sh <file>
# After an interruption, look into the list of Files first. If the file is not there yet, run
# this again: it goes on where it stopped.
set -euo pipefail
file=$1
size=$(stat -Lc %s -- "$file") modified=$(date -r "$file" +%s%3N)
part=$(mktemp)
trap 'rm -f "$part"' EXIT

# Sends a request until there is an answer, which is then in $answer. If nothing moves for 2
# minutes, it tries again. The server needs some time for the answer to a large chunk.
request() {
  local status
  while true; do
    if answer=$(curl -sS --connect-timeout 10 --speed-limit 1 --speed-time 120 -w '\n%{http_code}' \
      -H "Authorization: Bearer $KEY" "$@"); then
      status=${answer##*$'\n'} answer=${answer%$'\n'*}
      case $status in 500 | 502 | 503 | 504) ;; *) return ;; esac
    fi
    echo "No useful answer. Trying again in 5 seconds." >&2
    sleep 5
  done
}

request "$DFS/allowance"
chunk_size=$(jq .chunk_size <<< "$answer")
request -H "Content-Type: application/json" "$DFS/uploads" -d "$(
  jq -n --arg name "${file##*/}" --arg size "$size" --arg modified "$modified" \
    --arg attempt "$(mktemp -u XXXXXXXXXXXXXXXXXXXX)" '{$name, $size, $modified, $attempt}')"
id=$(jq -r .id <<< "$answer") claim=$(jq -r .claim <<< "$answer")

while ! jq -e .file <<< "$answer" > /dev/null; do
  # After these two errors, the answer says where to go on.
  if ! jq -e '.error.code | IN(null, "wrong-offset", "chunk-corrupt")' <<< "$answer" > /dev/null; then
    jq -r .error.message <<< "$answer" >&2
    exit 1
  fi
  offset=$(jq .received <<< "$answer")
  echo "$offset bytes have arrived." >&2
  dd if="$file" of="$part" bs=1M iflag=skip_bytes,count_bytes skip="$offset" count="$chunk_size" status=none
  expected=$((size - offset < chunk_size ? size - offset : chunk_size))
  if [[ $(stat -c %s "$part") != "$expected" ]]; then
    echo "The size of the file has changed. Run this again to upload it as it is now." >&2
    exit 1
  fi
  sum=$(sha256sum < "$part" | cut -d' ' -f1)
  request -T "$part" "$DFS/uploads/$id?offset=$offset&sha256=$sum&claim=$claim"
done
jq -r .file.link <<< "$answer"
```

```sh
export DFS KEY
bash upload-in-chunks.sh big.iso
```

It is the same file if `name`, `size` and `modified`, the modification time in Unix milliseconds,
are the same. So a file that was begun in a browser can be continued with the script. If the
content has changed but these have not, the File becomes a mix of both. So do not change a file
while it is being uploaded.

If the script itself was stopped, look into the [list](#manage-files) before you run it again. It
may have sent the last chunk without having read the answer. Then the file is already a File, and
another run makes a second one. If the Upload is discarded while the script is running, it stops with
an error.

`POST /api/v1/uploads` takes this JSON object:

| Field | Meaning |
| --- | --- |
| `name`, `size`, `modified` | Describe the file. All three are necessary. |
| `limits` | An object with `expiry_days` and `max_downloads`. If one is missing in there or empty, it is not limited. Without `limits`, the defaults apply to a new Upload, and one that goes on keeps what it has. |
| `password` | The Download Password. If it is missing or empty, an Upload that goes on keeps the one it has. |
| `attempt` | A random text of up to 64 bytes, for a request that may be repeated because its answer can get lost. |

A repeated `attempt` leads to the same Upload as the first time and does not change its `limits` or
`password`. If that Upload is a File by now, the answer has `file`, and no second File comes into
being. If neither exists any more, the answer is `404` with `no-upload`, so an Upload that was
discarded does not come back. Use a new `attempt` for every upload, also if the file has changed. DFS
forgets them after 30 days at the earliest; a repeated one counts as new then.

For example, this starts an Upload with both and shows its ID:

```sh
UPLOAD=$(curl -sS -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" "$DFS/uploads" \
  -d '{"name": "report.pdf", "size": 1000, "modified": 0,
       "limits": {"expiry_days": 7, "max_downloads": 3}, "password": "correct horse"}' | jq -r .id)
echo "$UPLOAD"
```

| Request | Effect |
| --- | --- |
| `GET /api/v1/uploads` | Lists the unfinished Uploads in `uploads`, with `name`, `size` and the fields below. |
| `GET /api/v1/uploads/{id}` | Says how far one is. If it is finished, the answer has `file`. |
| `DELETE /api/v1/uploads/{id}` | Discards an Upload. The answer has `"discarded": true`. If the last chunk was faster, the answer is `409` with `discard-finished` and `file`. |

```sh
curl -H "Authorization: Bearer $KEY" "$DFS/uploads"
curl -H "Authorization: Bearer $KEY" "$DFS/uploads/$UPLOAD"
curl -X DELETE -H "Authorization: Bearer $KEY" "$DFS/uploads/$UPLOAD"
```

The answers have these fields, as far as they apply: `id`, `received`, `limits`, `has_password`,
`remove_at` for when the Upload is removed if no further chunk arrives, and `claim` in the
answer to `POST`. Whoever starts or continues an Upload gets a new claim, and the earlier one is
no longer valid. So only one sender at a time writes to it.

## Manage Files

`$ID` is the `id` of a File, from the answer to its upload or from the list. This lists all your
Files, with their ID, name and size:

```sh
curl -sS -H "Authorization: Bearer $KEY" "$DFS/files" | jq -r '.files[] | [.id, .name, .size] | @tsv'
```

`GET /api/v1/files` answers with `files`, a list of [Files](#a-file), `used`, the bytes that they
take up, and `free`, the free bytes on the server. `sort` in the query can be `date` or
`size`, or `-date` or `-size` for the reverse order. Otherwise the newest is the first.

```sh
ID=$(curl -sS -H "Authorization: Bearer $KEY" "$DFS/files?sort=-date" | jq -r '.files[0].id')
curl -H "Authorization: Bearer $KEY" "$DFS/files/$ID"
```

**Change the File Limits.** This replaces both, unless you ask to keep one. `max_downloads` includes
the Downloads so far; if it is missing or empty, there is no maximum.

```sh
curl -X PUT -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  "$DFS/files/$ID/limits" -d '{"expiry": "days", "expiry_days": 30, "max_downloads": 10}'
```

| `expiry` | Meaning |
| --- | --- |
| `"days"` | `expiry_days` from now. |
| `"keep"` | The File keeps the expiry that it has, or none. |
| `"never"` | No expiry. Not possible if your User Limits limit it. |
| `"longest"` | The latest expiry that your User Limits allow. `latest` must be the time in `longest_expiry.at` in the answer to `GET /api/v1/files/{id}`. |

To change only the expiry, send `"keep_max_downloads": true` and leave out `max_downloads`. The File
then keeps the maximum that it has at the moment of the change, or none, also if somebody has just
changed it. With both, even if `max_downloads` is empty or `null`, the answer is `bad-request` and
nothing changes. To change only the maximum, send `"expiry": "keep"`.

```sh
curl -X PUT -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  "$DFS/files/$ID/limits" -d '{"expiry": "days", "expiry_days": 30, "keep_max_downloads": true}'
```

Changes to the same File Limit at the same time are not noticed: the last one counts. Without
`keep_max_downloads`, a request also overwrites a maximum that was set after you read the File.

**Set or change the Download Password, or remove it.** The first command reads the password without
showing it, and nobody sees it in the list of processes:

```sh
read -rsp "Download Password: " PASSWORD
printf %s "$PASSWORD" | jq -Rs '{password: .}' | curl -X PUT -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" "$DFS/files/$ID/password" -d @-
curl -X DELETE -H "Authorization: Bearer $KEY" "$DFS/files/$ID/password"
```

**Delete a File** for good:

```sh
curl -X DELETE -H "Authorization: Bearer $KEY" "$DFS/files/$ID"
```

These changes are answered with `204` and no content.

### A File

| Field | Meaning |
| --- | --- |
| `id`, `name`, `size` | The size is in bytes. |
| `owner_id` | The ID of its Owner. |
| `link`, `direct_link` | See [Links](../README.md#links). |
| `uploaded_at` | The end of the upload. All times are like `2026-12-26T12:00:00Z`. |
| `downloads`, `last_download_at` | How many Downloads there were, and the last one. |
| `expires_at`, `max_downloads` | The [File Limits](../README.md#file-limits). |
| `has_password` | `true` if there is a Download Password. |
| `content_missing` | `true` if the content is not on the server, or not all of it, for example after a [restore](../README.md#backup-restore-and-upgrade). The links do not work then, for anybody. Once the content is back, this is missing, and the links work as before, with the File Limits and the Download Password. |
| `expired_at`, `remove_at` | Only of an Expired File: since when, and when it is removed for good. After a restore, nothing is removed for 24 hours, so that can be later. |
| `longest_expiry` | Only from `GET /api/v1/files/{id}`, and only if your User Limits limit the expiry: the latest time that you can choose in `at`, the whole `days` until then, and in `is_over` whether you can only keep the expiry. |

What does not apply is missing: a File without `expires_at` does not expire.

A key does not open links. Recipients use [Direct
Links](../README.md#download-password) without one.

## Allowance

How much of your storage is used, and what applies to your uploads:

```sh
curl -H "Authorization: Bearer $KEY" "$DFS/allowance"
```

| Field | Meaning |
| --- | --- |
| `used` | Bytes of all your Files and unfinished Uploads. |
| `reserved_size` | The part of it for Uploads that are not finished, each with its full size. This includes single requests that are running. |
| `max_file_size` | The largest file that you can upload, in bytes. |
| `chunk_size` | The largest chunk that the server accepts, in bytes: its setting `DFS_CHUNK_SIZE`. |
| `max_storage`, `max_expiry_days` | Your other User Limits. If one is missing, it is not limited. |
| `default_limits` | `expiry_days` and `max_downloads` of an upload that does not choose any. |

## Errors

The status says whether a request has succeeded. If not, the answer says why:

```json
{"error": {"code": "too-large", "message": "The file is too large. At most 10 GB is allowed.", "maximum": 10737418240}}
```

`code` is for programs and stays the same. `message` is for people, in English or Hungarian,
depending on the header `Accept-Language`. `minimum` and `maximum` are there if a number was out
of range; for `no-storage` and `no-space`, `maximum` is how many bytes are left, and it is missing
if that is 0. Something in front of DFS, like Nginx, can also answer, and then not with JSON.

By default, `curl` ends successfully even if there was an error. In scripts, use
`--fail-with-body`:

```sh
if ! answer=$(curl -sS --fail-with-body -T big.iso -H "Authorization: Bearer $KEY" "$DFS/upload/big.iso?expiry_days=0"); then
  echo "The upload has failed: $answer" >&2
fi
```

For all endpoints:

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `bad-request` | The query or the JSON cannot be read, or has unknown fields, or its fields contradict each other. |
| 401 | `wrong-key` | The API Key is wrong or has been revoked. There is no wait after that. |
| 401 | `signed-out` | There is no API Key in the request. |
| 403 | `user-disabled` | The User of the key is disabled. |
| 403 | `not-with-key` | This is only for Users who have signed in. |
| 404 | `not-available` | There is no such endpoint or no such File, or it belongs to somebody else. |
| 412 | `other-user` | `user` in the query is not the User of the key. |
| 500 | `error` | An error in the server. Its log says more. |

For uploads, of both kinds unless the last column says something else ("Chunks" stands for all
requests of that method):

| Status | `code` | Meaning |
| --- | --- | --- |
| 413 | `too-large` | Larger than the server allows. |
| 413 | `too-large-for-user` | Larger than your User Limits allow. |
| 422 | `bad-name` | A name has 1 to 255 characters, without `/`. |
| 422 | `bad-expiry-days`, `bad-max-downloads` | Not a number in the possible range. |
| 422 | `expiry-too-long` | Your User Limits do not allow this expiry, or none. |
| 422 | `download-password-length` | The Download Password is too short or too long. |
| 507 | `no-storage` | There is not enough room in your storage. |
| 507 | `no-space` | There is not enough space on the server. |
| 400 | `bad-parameter` | Single request: a parameter is unknown, or there twice. |
| 400 | `upload-incomplete` | Single request: less has arrived than announced. |
| 408 | `upload-paused` | Single request: no data for 10 minutes. |
| 411 | `length-required` | Single request: the size is not known. |
| 422 | `bad-sha256` | Single request: not 64 hexadecimal digits. |
| 422 | `wrong-sha256` | Single request: the content is not the announced one. |
| 422 | `bad-password-header` | Single request: `Download-Password` is there twice, or not in UTF-8. |
| 507 | `upload-disk-full` | Single request: the disk is full. |
| 507 | `disk-full` | Chunk: the disk is full. What has arrived stays, and you can continue once there is space. |
| 400 | `chunk-incomplete` | Chunk: less has arrived than announced, or no data for 10 minutes. Ask where to go on. |
| 404, 410 | `no-upload` | Chunks: this Upload does not exist any more. |
| 404 | `no-protected-upload` | Chunks: only with fields of `POST` that are for the pages and not described here. |
| 409 | `discard-finished` | Discarding: the Upload is already a File, which is in `file`. |
| 507 | `discard-disk-full` | Discarding: the disk is full, and the Upload is still there. |
| 409 | `wrong-offset` | Chunk: go on at `received`. |
| 409 | `superseded` | Chunk: a newer request has continued the Upload. |
| 413 | `chunk-too-large` | Chunk: larger than `chunk_size`, or than what is missing. |
| 422 | `chunk-corrupt` | Chunk: it does not have the announced SHA-256. Send it again. |
| 423 | `taken-over` | Chunk: somebody else has continued the Upload, so the `claim` is no longer valid. |

For changes to Files, besides those for the expiry, the maximum and the password above:

| Status | `code` | Meaning |
| --- | --- | --- |
| 422 | `days-not-chosen` | There are `expiry_days`, but `expiry` is not `"days"`. |
| 422 | `expiry-too-late` | Your User Limits do not allow this expiry. The latest is in `latest`. |
| 422 | `expiry-over` | The longest expiry has passed, so it can only be kept. |
| 422 | `longest-expiry-changed` | `latest` is not the longest expiry any more. The new one is in `latest`. |
| 422 | `no-longest-expiry` | Nothing limits the expiry, so there is no `"longest"`. |
| 507 | `limits-disk-full`, `download-password-disk-full`, `delete-disk-full` | The disk is full, and nothing has changed. |
