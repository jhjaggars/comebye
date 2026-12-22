Compact the archive store

## Design

Old archive segments are rewritten into fewer, larger ones, and the index follows. A nightly schedule runs it.

## Accepted decisions

- D1 Landing: land each slice once it reports.
- D2 Compaction time: nightly.

## Slices

- [x] S1: the segment writer
- [ ] S2: the index pass
- [ ] S3: the nightly schedule (starts after S2 has landed on green CI)
