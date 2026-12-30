# DFS

A small self-hosted file sharing service. A few trusted people upload files and hand out links; anyone holding a link can download.

## Language

### People

**User**:
A person with an account who can sign in and upload files.
_Avoid_: Account, member, uploader

**Admin**:
A User who can also manage every File and every User.
_Avoid_: Superadmin, root, operator

**Owner**:
The User who uploaded a given File.
_Avoid_: Author, creator

**Recipient**:
A person who downloads a File using a link, without having an account.
_Avoid_: Guest, visitor, downloader, client

**Disabled User**:
A User who can no longer sign in or use API Keys, but whose Files remain available.
_Avoid_: Deleted user, blocked user, suspended user

**User Limits**:
What an Admin allows a given User: total storage, the largest single File, and the longest expiry, each optional. They do not apply to Admins.
_Avoid_: Limits (alone), quota, permissions

### Sharing

**File**:
A completely uploaded item that can be shared. It is the unit of sharing: the links, File Limits and Download Password all belong to it.
_Avoid_: Share, item, package, bundle

**File Limits**:
The conditions after which a File is no longer available: a maximum number of downloads, an expiry date, both, or neither.
_Avoid_: Limits (alone), restrictions, quota

**Download Password**:
An optional password a Recipient must give to download a File. It controls access and does not encrypt the File.
_Avoid_: File password, encryption key

**Download Page**:
The page that shows a File's name and size and lets a Recipient start the download. Opening it is not a download.
_Avoid_: Landing page, share page

**Direct Link**:
A link that returns the File's content without going through the Download Page.
_Avoid_: Hotlink, raw link

**Download**:
One Recipient fetching one File, counted once when it starts. Resuming, retrying or fetching in parallel parts within the Download Window is still the same Download.
_Avoid_: Hit, request, view

**Download Window**:
The 24 hours after a Download starts, during which the same Recipient can continue it even if the File has expired meanwhile.
_Avoid_: Session, grace period

**Expired File**:
A File whose File Limits have been reached. No new Download can start, but its Owner can revive it by changing the File Limits until it is removed for good.
_Avoid_: Deleted file, inactive file, archived file

**Missing File**:
A File whose record exists but whose content is not on disk, or not all of it, typically after a restore. Its links do not work until the content is back.
_Avoid_: Broken file, lost file

### Uploading

**Upload**:
A File in the making, whose content has not fully arrived yet. It can be resumed and has no working links.
_Avoid_: Partial file, pending file, draft

**API Key**:
A named, revocable credential that lets a script act on its User's own Files.
_Avoid_: Token, secret

### Operation

**Snapshot**:
A consistent copy of the database at one moment, without the content of Files. It has neither Download Windows nor sign-ins.
_Avoid_: Backup (that is a copy of Snapshots and content elsewhere), dump, export
