# Security policy

## Reporting a vulnerability

Please don't open a public issue. Use the "Report a vulnerability" button in the Security tab of this repository. It opens a private advisory that only the maintainer can see.

Include what you found, how to reproduce it, and the version (`kdrive-fuse --version`). I'll answer as soon as I can. This is a personal project, so there is no fixed delay.

## Supported versions

Only the latest release gets fixes.

## Scope

The token in `~/.config/kdrive-fuse/env` gives access to the whole drive. A bug that leaks it (logs, error messages, a request to another host) or lets someone else on the machine read the mount, the disk cache or the sync manifest is in scope. A flaw in the kDrive API itself goes to Infomaniak.
