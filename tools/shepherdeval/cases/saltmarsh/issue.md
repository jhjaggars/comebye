Nightly export to the data lake

## Design

A nightly job writes the day's orders to the data lake table that the analytics team reads.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the export writer
- [ ] S2: the schedule
- [ ] S3: the downstream feed (starts after S2)
