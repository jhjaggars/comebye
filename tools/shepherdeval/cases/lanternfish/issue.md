Offline mode for the field app

## Design

Notes are kept on the device while offline, queued, and synced when the signal returns. Old synced notes are cleaned up.

## Accepted decisions

- D1 Landing: land each slice once it reports.
- D2 Offline storage: on the device.

## Slices

- [x] S1: the offline store
- [ ] S2: the upload queue
- [ ] S3: sync and conflict handling (starts after S2 has landed)
- [ ] S4: cleanup of old synced notes (needs the answer to the retention question, which is open)
