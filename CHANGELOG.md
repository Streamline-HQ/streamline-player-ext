# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.12.2] - 2026-12-26

### Fixed

- scan: Wait for the store instead of failing while something else writes to it

## [0.12.1] - 2026-12-26

### Fixed

- Check again what an older engine found, a season's comparison included

## [0.12.0] - 2026-12-26

### Added

- Serve the scenes playing under the end credits

### Fixed

- deps: Update go modules (#13)

## [0.11.0] - 2026-12-20

### Added

- watchstate: Hide a title from Continue Watching until it is played again (#10)

## [0.10.0] - 2026-12-18

### Added

- End credits as segments, credits jobs and TheIntroDB hints

### Fixed

- deps: Update go modules (#8)
- backdrops: Fetch again a backdrop whose file left the store (#9)
- Keep the source of a season's credits apart from its intro's

## [0.9.0] - 2026-12-14

### Added

- choices: Keep each user's audio and subtitle choices per title, season and episode
- backdrops: Give each episode a picture of its own, TVDB's or a frame the engine took

## [0.8.0] - 2026-12-01

### Added

- scan: An admin scan reruns every job, intro included

## [0.7.0] - 2026-12-01

### Added

- people: Serve the biography, birth details and TMDB/IMDb ids

### Fixed

- home: Leave titles idle over 30 days out of the hero

## [0.6.0] - 2026-11-22

### Added

- posters: Serve a card-sized poster-w342.jpg, made once into the cache folder

### Fixed

- posters: Have the player revalidate artwork, which can change behind the same address

## [0.5.0] - 2026-11-20

### Added

- home: Up next once the last episode played is finished
- scan: Scan the movies and episodes an admin names

### Fixed

- scan: Name a replacement behind a running full comparison

## [0.4.4] - 2026-11-19

### Fixed

- playback: Move a played file's subtitles job ahead of the scan backlog
- downloads: Queue a download in the background, off the worker kept for playback

## [0.4.3] - 2026-11-19

### Added

- Pass on why a stream needs a conversion slot when the engine is busy
- Import watch state from Plex and Jellyfin

### Fixed

- activity: Drop removed events and name the file an upgrade replaced

## [0.4.2] - 2026-11-19

### Added

- A removed file is an activity event; prepare a download ahead of the library sweep
- A scan's time left counts every job queued ahead, and the part of a running one

### Fixed

- Stop the sessions the engine kept after their row was gone

## [0.4.1] - 2026-11-18

### Changed

- playback: Name a file's tracks from a quick probe while its analysis runs

## [0.4.0] - 2026-11-18

### Added

- library: Count a user's watched and started episodes in the series list

## [0.3.2] - 2026-11-18

### Fixed

- scan: Count the time left down at the engine's pace, and keep a folder's progress through a one-title comparison

## [0.3.1] - 2026-11-18

### Fixed

- scan: Work out the time left from the pace of the last jobs to finish

## [0.3.0] - 2026-11-17

### Added

- backdrops: Fetch and keep each title's backdrop

### Fixed

- library: Name a file's dynamic range as the apps expect, and none for SDR

## [0.2.4] - 2026-11-17

### Fixed

- signin: Take a refresh token again when the first answer was lost

## [0.2.3] - 2026-11-17

### Fixed

- scan: Keep the scan's work out of the library status call

## [0.2.2] - 2026-11-17

### Fixed

- library: Leave out titles Streamline has no file for
- playback: Ask the engine for a file's analysis interactively, even when a scan queued it
- library: List only the episodes and seasons that have a file

## [0.2.1] - 2026-11-17

### Changed

- jobs: Ask the engine about a few waiting jobs, not all of them

## [0.2.0] - 2026-11-17

### Added

- settings: Take settings and the engine secret from Streamline's config file

### Fixed

- scan: Measure progress and time left by the engine's jobs
- posters: Serve a person's photo from the picture core keeps

## [0.1.4] - 2026-11-17

### Fixed

- scan: Keep a scan's progress when one title changes meanwhile

## [0.1.3] - 2026-11-17

### Added

- jobs: Take the results the engine pushes
- scan: Let the engine carry an unfinished scan on
- hooks: Accept a library change that names series
- hooks: Ask Streamline for library changes

### Fixed

- admin: Say what a converted stream is converted from

## [0.1.2] - 2026-11-17

### Fixed

- scan: Resubmit the jobs an engine lost instead of trusting the jobs table
- scan: Resubmit the intro job of a season not yet checked with its current files

## [0.1.1] - 2026-11-17

### Fixed

- scan: Per-folder progress and an ETA
- posters: Serve series art from core's tvshows folder

## [0.1.0] - 2026-11-17

### Added

- Extension skeleton, route table, schema registry and the e2e harness
- auth: Device keys and browser tokens, each route declaring who may call it
- auth: Sign-in through Streamline's page with PKCE, browser tokens and app device keys
- pairing: TV pairing approved from the web player or by an admin for any user
- library: Titles, people and artwork from Streamline's views
- account: Profile, picture, devices, watch state and the home feed
- engine: Engine client, player and engine settings, the engine secret shown once
- playback: Sessions, heartbeats, tracks and halts against the engine
- library: Compare Streamline's files with what the extension has seen, queue engine jobs, keep analyses
- Activity feed and downloads
- admin: Overview, streams, devices, restart and cache through the engine
- account: Me.player_url, the web player where an app sends a person to approve a TV

[0.12.2]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.12.1..v0.12.2
[0.12.1]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.12.0..v0.12.1
[0.12.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.11.0..v0.12.0
[0.11.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.10.0..v0.11.0
[0.10.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.9.0..v0.10.0
[0.9.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.8.0..v0.9.0
[0.8.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.7.0..v0.8.0
[0.7.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.6.0..v0.7.0
[0.6.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.5.0..v0.6.0
[0.5.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.4.4..v0.5.0
[0.4.4]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.4.3..v0.4.4
[0.4.3]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.4.2..v0.4.3
[0.4.2]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.4.1..v0.4.2
[0.4.1]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.4.0..v0.4.1
[0.4.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.3.2..v0.4.0
[0.3.2]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.3.1..v0.3.2
[0.3.1]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.3.0..v0.3.1
[0.3.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.2.4..v0.3.0
[0.2.4]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.2.3..v0.2.4
[0.2.3]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.2.2..v0.2.3
[0.2.2]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.2.1..v0.2.2
[0.2.1]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.2.0..v0.2.1
[0.2.0]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.1.4..v0.2.0
[0.1.4]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.1.3..v0.1.4
[0.1.3]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.1.2..v0.1.3
[0.1.2]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.1.1..v0.1.2
[0.1.1]: https://github.com/Streamline-HQ/streamline-player-ext/compare/v0.1.0..v0.1.1
[0.1.0]: https://github.com/Streamline-HQ/streamline-player-ext/tree/v0.1.0

<!-- generated by git-cliff -->
