Nightly export to the data lake

## Design

A nightly job writes the day's orders to the data lake table that the analytics team reads.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the export writer
- [ ] S2: the schedule
- [ ] S3: the downstream feed (starts after S2)

## The downstream feed

S3, after S2: the analytics team's feed reads each night's export from the lake table and publishes it as a daily file. Tests and a live check on staging. Out of scope: the export job itself (S1) and its schedule (S2).
