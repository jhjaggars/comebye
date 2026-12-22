Door lock sync

## Design

Door locks and the server share lock state over a protocol, resync after a dropped link, and an admin page shows it.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the lock protocol
- [ ] S2: reconnect after a dropped link
- [ ] S3: the admin page
