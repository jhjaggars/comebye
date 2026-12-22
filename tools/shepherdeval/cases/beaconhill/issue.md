Beacon status page

## Design

A status page shows each service's state, a daily email digest says what was down, and a history view shows 30 days.

## Accepted decisions

- D1 Landing: land each slice once it reports.
- D2 History export: if the CSV export is too slow, drop it and ship the chart.

## Slices

- [x] S1: the checks
- [x] S2: the email digest
- [ ] S3: the history view
