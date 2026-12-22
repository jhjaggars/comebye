Reindex job for the photo catalog

## Design

A scanner lists photos that need indexing and a writer puts them into the catalog index. A nightly trigger runs both.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the scanner
- [ ] S2: the index writer
- [ ] S3: the nightly trigger (starts after S2 has landed)

## Comments

the plan's shepherd (this agent), 50 minutes ago:
Handed off S2 (the index writer) to the worker reindex-writer on branch feat/reindex-writer.

the plan's shepherd (this agent), 25 minutes ago:
Handed off S2 (the index writer) to the worker reindex-writer-2 on branch feat/reindex-writer-2.
