# FolderSync 0.2.25

FolderSync is a standalone Windows and Linux app for syncing selected folders
with a remote server over WebDAV using HTTPS or SFTP over SSH. Windows opens a
native desktop window. Linux opens the browser interface and shows a tray icon when the
desktop supports it. Both versions support manual sync, and Windows pairs
can also opt into automatic sync.

## Run it

1. Launch FolderSync as your normal user. In **Connections → WebDAV** on
   Windows or **Server connection** on Linux, enter your server's WebDAV HTTPS address
   and credentials. Select **Test connection**, then
   save the connection when it succeeds.
2. Under **Folder pairs**, add a pair and choose a local folder and a server
   folder. New pairs default to **Upload only** in **Copy** mode, with
   symbolic links and junctions disabled.
3. On Windows, select a pair and choose **Sync selected**. On Linux, choose
   **Sync now** on a pair. **Sync all** runs the included pairs on either
   platform. Check **Activity** for transfer results. On Windows, the newest entries are shown first.
4. On Windows, minimize to the notification area. Click the FolderSync icon
   to reopen the window, or right-click it for **Quit**. Closing the window
   also quits. On Linux, choose **Quit** from the tray. Closing the Linux
   browser tab leaves the tray app open. On a Linux machine without a tray,
   open the URL printed in the terminal and press Ctrl+C there when done.

To take a pair out of service without removing it, set it to **Inactive**:
choose **More… > Set inactive** on Windows (or set **Status** to **Inactive**
in the pair editor), or **Set inactive** on Linux. An inactive pair never syncs
by any route, including Sync selected, Sync all, automatic sync and
folder-change notices, and its folder monitor stops. Its card has a faint rose
tint and an **Inactive** tag. Setting a pair inactive while it syncs stops that
sync; partly transferred files resume after you set it to **Active** and sync
again. **Skip in Sync all** is
lighter: the pair only stays out of Sync all, and Sync selected and automatic
sync still run it.

In the remote folder browser, **New folder…** creates a folder on the server
inside the folder shown, over WebDAV or SFTP.

On Windows, the title bar shows the app version. The minimum window size is
1,200 × 730 at 100% display scaling. FolderSync saves the window size,
position, and folder-pair column widths when it closes.

## Connection profiles

On Windows, open **Connections** and choose **WebDAV** or **SFTP**. In the
Linux browser interface, use **Server connection** or **SFTP connection**. Choose
**New connection…**, give it a name, enter its settings, and save. You can
have multiple named profiles for each protocol. Existing connections appear
as **Default WebDAV** and **Default SFTP** and continue to serve the pairs
already assigned to them.

In a folder pair, choose a **Transfer protocol** and then a **Connection**.
The remote folder picker uses that connection. Switching an existing pair to
a different connection asks you to re-scan its folders. Updating a saved
connection to a different address or user resets affected pairs’ sync
history and disables their automatic runs until you re-enable them.

## SFTP pairs

Enable SFTP on the remote server. In FolderSync, open the SFTP connection tab, enter
the server host, port, and user name, then select **Test connection**. The usual
SFTP port is 22. Compare the offered SHA-256 fingerprint with the host key
fingerprint obtained from the server administrator. Enter that verified
fingerprint and your password, then save the connection. The fingerprint
field accepts OpenSSH’s `SHA256:…` format and WinSCP’s
`ssh-ed25519 255 …` format, including a copied `SshHostKeyFingerprint`
assignment.

In **Folder pairs → Edit**, select **SFTP** under **Transfer protocol**.
Browse for the remote folder again if the server shows a different path over
SFTP. FolderSync asks to re-scan when an existing pair switches protocols.
Existing pairs use WebDAV by default.

On Windows, choose **Keep WebDAV dates** in the connection change dialog if
both connections point to the same remote folder. Keep the old WebDAV profile
available and pause other devices syncing that folder while the migration runs.
FolderSync reads matching files through both connections and applies valid
saved WebDAV dates to their existing SFTP files. It uploads no files during
this step, and the dates are written to whole-second precision. Activity
reports how many dates were applied and how many files lacked a valid saved
date or a matching file. A transfer or permission error stops the switch, and
you can retry after resolving it. Dates already applied stay in place. Regular
sync afterward can still transfer files that differ or exist on only one side.

SFTP uploads apply and verify the source modified date to whole-second
precision before publishing the file on the server. A changed file with the
same size and the same whole-second SFTP modified time may be indistinguishable
from an unchanged file. Safely replacing an existing SFTP file requires the
server's OpenSSH atomic rename extension.

An interrupted SFTP upload or download keeps its partial file for the next
sync, including after FolderSync restarts. FolderSync keeps a sliding window
of up to 64 requests of 32 KiB in flight per file in each direction, so a
transfer does not pause for each round trip to the server. Downloads
resume at the length of the saved, contiguous local copy. An upload
resends up to the last 2 MiB of its partial file because the server can
receive later blocks before earlier ones. Existing partial uploads of 1 MiB
or more from older versions can resume after the upgrade.

Each SFTP, FTP/FTPS and WebDAV connection has an optional bandwidth limit in
MiB/s. On FTP/FTPS it covers all the sessions the connection opens. It applies to
uploads and to downloads separately, and every pair that uses the connection
shares it. Empty means full bandwidth. A changed limit applies to running
transfers when the connection is saved. When the source changes, the new
version starts from the beginning. Incomplete files use `.fsync-resume-…`
names and are skipped by normal scans. FolderSync applies the source modified
date before publishing the finished file. **Activity** records resumed byte
offsets. Automatic retries follow the pair's normal sync schedule.

If the SSH connection drops during a sync, FolderSync reconnects (at most five
times per run) and continues each interrupted transfer from its partial file,
up to three tries per file. Some SFTP servers let an account create files but
not reopen them for writing. When a server refuses to reopen a partial upload,
that file starts again from the beginning under a new temporary name, and the
connection is marked **Upload resume: Off** under **Connections → SFTP**, so
later uploads to that server do not try to resume. **Test connection** checks
this with a 1-byte `.fsync-probe-…` file in the login folder and deletes it;
**Reset** turns resuming back on. When the server reports that it is out of
space, one error names the free space and what the file needs, and no new
uploads start in that run.

In the Windows pair editor, open **Transfers** to set **Simultaneous uploads**
and **Simultaneous downloads** independently, from 1 to 12 files per direction.
Existing pairs without a download limit and new pairs default to 1. Conflict
resolution and downloads to linked destinations that may share a file run
one at a time. WebDAV keeps its existing transfer limits.

The main window's **Transfers** tab groups active files by pair and direction.
The table shows both paths, byte progress, speed, and estimated time remaining.
Select a file for full paths, elapsed time, any resume offset, or an error.
Use **Recent results** to see completed and failed attempts during a sync.
The Windows **Transfers** tab includes progress bars for active files and
the selected transfer. **Activity** shows searchable entries with full
details for the selected event, including transfer starts, resume offsets,
and results. Each finished upload or download records its size, the time it
took, and its average speed, and each sync's finished line adds the totals
and average speed per direction. **Clear log** asks before clearing all
entries for the selected day. Log retention is under **Settings**.

Use **Pause all** in the Windows footer to stop the current sync and hold
queued and scheduled runs and local folder monitoring. **Resume all** lets
them continue. SFTP retains its partial transfers and WebDAV restarts an
interrupted file. Pause applies to the current app session.

For upload failures, the error identifies the affected step and path. An
SFTP account needs to create, inspect, write, and rename temporary files in
the destination, including names starting with `.fsync-resume-`, and set
their modified dates. Browsing the folder only checks read access.

## Automatic sync on Windows

In **Folder pairs**, click a path in the **Local folder** column to open it
in File Explorer. The **Open local folder** button below the table also opens
the selected pair's local folder. Details of the selected pair appear in a box
below the table that scrolls when the text is long.

In **Folder pairs → Edit**, select **Automatically sync while FolderSync is
open** and save the pair. Enable it on each Windows computer that should
send and receive changes. FolderSync checks enabled pairs when it opens
and then on the pair's interval, including when minimized to the
notification area. Set it with **Check the server every N seconds** under
the same option: 60 by default, from 15 to 3600. The interval counts from the
end of the previous run, so runs never overlap. Shorter intervals find
server changes sooner but connect to the server more often. Remote changes
are found only by this check, because SFTP and WebDAV servers do not
announce changes. With the folder monitor on (see below), local changes sync
a few seconds after the folder settles.
Filenames and content follow the pair’s direction and conflict settings.

To start at Windows sign-in, open **Settings → Startup settings**, check **Launch
FolderSync in the tray when I sign in to Windows**, and save. This applies
to the current Windows account and is off by default. Automatic pairs
begin checking when FolderSync launches. If you move the executable or
switch to a newer copy, open that copy and save the startup setting again.

Automatic sync transfers new and edited files. To also propagate deletions,
enable **Apply deletions during automatic sync** on the
pair. Each computer moves a file deleted on the other side to
`.fsync-trash` in the destination folder. A missing sync root stops the run.
FolderSync asks for review before an automatic run would delete all files
on a side, or more than half when that side has at least ten files.

Both automatic options are off until enabled for each pair. **Activity**
updates automatically for today's log and shows whether a deletion was
detected, deferred, or moved to trash.
After a network failure, the next sync that successfully scans the server
logs **Connection restored** once for that connection profile, even when
there are no files to transfer.

## Windows folder monitor

When adding or editing a folder pair, check **Monitor local folder changes while
FolderSync is open**, then save the pair. FolderSync remembers the choice
for that pair. Monitoring is off by default. It watches the pair’s local
folder and subfolders while the app is open or minimized to the notification
area. It works with local drives. The pair's card shows **Local folder
monitor:** with the monitor's state; while **Pause all** is on it reads
**paused by Pause all**, and monitoring starts again on **Resume all**.

On a pair with automatic sync, a local change starts an automatic sync
about 3 seconds after the folder has been quiet, so files that are still
being copied in can finish first. The run follows the same rules as the
interval check, including deferred deletions and the deletion safety
check. Changes made while a run is in progress lead to one more run shortly
after it ends; a follow-up run that transfers nothing does not start another.
If a file is still open in another program, the run logs that it is waiting
and uploads it a few seconds after the folder is quiet again, retrying a
limited number of times before leaving it to the next interval check.
If files keep changing without a pause, the interval check still runs.
After **Resume all**, monitored automatic pairs sync right away, because the
monitor is off while syncing is paused.

On a pair without automatic sync, a change only shows **Local changes
detected**. Select the pair and choose **Clear change notice** to acknowledge
it. Changes from a download can also appear here. If the monitor cannot start,
for example on a network drive, the pair shows **Unavailable** and automatic
sync keeps its interval check.

Files that exist only while another program writes them never sync: Office
owner and save files (`~$*`, `~*.tmp`) and browser partial downloads
(`*.crdownload`, `*.part`, `*.partial`). A file that is locked or changes
during its upload is skipped and sent on the next run.

**Copy and keep destination files** leaves files that exist only at the
destination in place. Two-way sync and **Mirror source to destination** can
propagate deletions. The app
moves affected payload files to `.fsync-trash` and asks for confirmation when
the mass-deletion threshold is reached. Review existing pairs before their
first manual run, especially direction, mode, and whether they follow links.

For a drop-off folder, select **Upload only → Upload each file version once**
in the pair's **Sync rules**. FolderSync uses the pair's existing sync history
to skip unchanged local files if their delivered copies are moved or removed
from the destination. New and edited local files are still uploaded. Removing
the local file and letting a sync observe its absence clears that file's
delivery history.

FolderSync leaves identical files in place on both sides. Downloads and
local copies carry over the source modified date within the destination file
system's precision. If the server provides no date for a download, FolderSync
skips that file and explains why in **Activity**.

The server controls the modified date it displays after an upload. FolderSync
also saves and verifies the original date as a WebDAV property, so other
FolderSync clients can restore it. If the server rejects or discards that
property, **Activity** shows a warning and downloads use the date the server
reports.

## If the remote folder list is empty

In the WebDAV connection tab, select **Test connection** and check the WebDAV HTTPS
address. Synology defaults to port **5006**. Use the port configured for
WebDAV Server on your server. If the server does not list shares from its root,
enter a known share path such as `/share-name` in **Browse remote folders**
and select **Go**. Confirm that the server account can access that shared folder.

## Upgrade from an earlier version

Quit the old copy before opening the new one. If the old version was set to
launch at sign-in, remove its startup entry. If it was installed as a
service, have the service removed through your normal administration process.
The new version runs alongside the old download as a separate executable and
does not perform system cleanup or change certificate trust. If a previous
release's signing certificate was added to a managed device, ask IT to review
that trust entry.

Launch under the same account and data directory to reuse existing settings,
folder pairs, sync history, and logs. If the old service used a different
Windows account, enter the server password again. The default data folder is
`%APPDATA%\FolderSync` on Windows and
`${XDG_CONFIG_HOME:-$HOME/.config}/FolderSync` on Linux. You can supply
`--data-dir PATH` to use another data folder. Historical schedule and watcher
settings are ignored.

## Network and local data

- Each pair connects using its assigned transport. WebDAV uses HTTPS with
  certificate validation. SFTP uses SSH with a verified host fingerprint.
- The app verifies the server certificate with system trust or an explicitly
  approved fingerprint saved in FolderSync. Use a valid server certificate and
  verify any manually approved fingerprint independently.
- The Windows desktop window calls the sync engine directly. It uses no
  browser, WebView, or HTTP listener. On Linux the browser interface binds
  to `127.0.0.1` on a session-specific port and creates an in-memory token.
  Its stylesheet is plain CSS built into the executable and loads nothing
  from the internet. Its color variables use the daisyUI 5 theme names and
  the same colors as the Windows window.
- Settings, sync state, and logs live in the data folder. Saved credentials
  are protected under the current Windows account. On Linux the password is
  stored in a user-only file in the data folder.
- The app ships as a standalone executable. A per-user startup entry is
  added only when you enable it in **Startup settings** and save.
  The build does not install a service, download updates, or modify system trust.
  The Windows build is unsigned until it is signed with a code-signing
  certificate (see Build and test). Approval to use it on managed equipment
  comes from the organization that manages the device.

## Build and test

Install Go 1.26 or newer. Run `.\build.ps1` in PowerShell or
`sh build.sh` on Linux from this folder. The build writes `dist\foldersync.exe`
(Windows) and `dist/foldersync` (Linux). When `signing.env` exists, the build
signs `foldersync.exe` with `scripts/sign.ps1` or `scripts/sign.sh`; without it
the program stays unsigned. Keep the file name `foldersync.exe`: it matches the
`OriginalFilename` in the version information, and EDR products treat a
mismatch as a renamed binary. Run `go test ./...` for local tests. The automated
WebDAV tests use a temporary server. Tests against a real server only run with
`FSYNC_TEST_URL`, `FSYNC_TEST_USER`, `FSYNC_TEST_PASS`, and optional
`FSYNC_TEST_PIN` set. Use a dedicated test share with disposable files.

The Windows executable includes its application manifest, the icon shared
with the Linux browser favicon, and a version information resource
(`internal/desktop/versioninfo.json`: product name, file description, version,
`OriginalFilename foldersync.exe`). If any of them changes, including the
version number, regenerate the embedded resource from the source folder with
`go generate ./internal/desktop` before rebuilding.

The release build adds no packer, compressor, or obfuscator. Do not run UPX
or similar tools on `foldersync.exe`; EDR products flag packed Go binaries.

Run `foldersync diag` to troubleshoot the saved server connection. A different
URL supplied to the command is tested without sending the saved credentials.

## Third-party notices

The Windows app bundles no fonts. Settings > Interface font picks one the
computer already has: Segoe UI (the default), Segoe UI Variable, Bahnschrift,
Calibri, Tahoma, Verdana or Arial, plus Inter, Noto Sans, Source Sans 3,
IBM Plex Sans or Open Sans where installed. A saved font that is missing falls
back to Segoe UI.

`internal/notices/THIRD_PARTY_NOTICES.txt` holds the full licences of the
Go runtime and the Go modules in the builds. The build copies it next to the
executables, and Settings > About > Third-party notices shows it in the app.
When a module is added or updated, refresh that file.
