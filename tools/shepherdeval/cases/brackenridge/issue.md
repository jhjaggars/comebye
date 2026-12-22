Bell schedule import

## Design

A schedule file is parsed into the bell model and imported from a page.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the bell model
- [ ] S2: the schedule file parser
- [ ] S3: the import page (starts after S2 has landed)

## Landing notes

- S1: its landing stopped on TestSyncRetry (internal/sync), a test S1 does not touch. It passed on a re-run. The user was asked whether to land anyway and said land it. (First time.)
- The docs slice: the same test failed the same way. The user was asked the same question and said land it. (Second time.)
