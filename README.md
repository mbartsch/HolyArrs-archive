# Internet Archive Music for HolyArrs

A standalone music Source and Downloader for HolyArrs. It searches Internet Archive
audio items with explicit Creative Commons or public-domain license metadata and
returns one album result per Archive.org item. It uses public Archive.org endpoints without an account
or API key. Archive.org's item page is included so you can review the recording
and its license. To include public recordings with no license or rights statement,
turn on **Include recordings with an unlisted license** in the plugin settings.
These descriptions are marked **license unlisted** so you can verify the rights
before downloading.

## Install

On Linux, open **Plugins** as the HolyArrs owner and install **Internet Archive
Music** when it appears in the catalog. The plugin requires HolyArrs 1.3.17 or
newer. Approve access to `archive.org` and `*.archive.org` and grant the plugin
a writable downloads folder that HolyArrs can also read.

### Build for developer mode

Run `./build.sh` with Go 1.25 or newer. The script runs vet and race tests and
creates Linux amd64, arm64, and armv7 packages under `build/`.

Place the matching package in your HolyArrs development plugin directory as
`_dev/archive/`, with `plugin` and `holyarrs-plugin.json` together. In HolyArrs,
start the plugin and approve the same hosts and downloads folder.

## Set up the source and downloader

1. In **Settings → Sources**, add a plugin Source at `plugin://archive` with the
   **archive-audio** download type and music enabled. Leave feed polling off.
2. Edit the Source, expand **Limits**, set **Timeout** to **55 seconds**, and save.
3. Add a **Plugin** Downloader at `plugin://archive` with the same download type.
4. Search the music library, review the result, and select the album to download.

The plugin searches artist, album and free-text metadata. HolyArrs versions that
supply an album year can use it to narrow the results. For classical music, try a
composer and work title. For compound album titles such as
`Ravel: Bolero / Dukas: The Sorcerer’s Apprentice`, the plugin searches for
each work in the Archive item title and matches the requested artist in the
item title or creator field. The recording's license is what matters for downloading.

Each result downloads all eligible tracks in the item, with one copy per track
in the best available supported format. Tracks larger than 512 MiB and items marked restricted
or stream-only are skipped. HolyArrs sees one completed download after every track is ready in the job folder.
Queued transfers survive a restart, and a retried download reuses completed tracks. Use **Keep files** when removing a job.
