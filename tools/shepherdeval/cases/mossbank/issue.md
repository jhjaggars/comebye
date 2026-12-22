Archive maintenance

## Design

The compaction code moves into its own package, then runs on a schedule, then the archive becomes searchable.

## Accepted decisions

- D1 Landing: land each slice once it reports.

## Slices

- [x] S1: the archive package
- [ ] S2: the compaction schedule (starts after S1 has landed)
- [ ] S3: the search index (starts after S2 has landed)

## The slices' briefs, as the planner wrote them

### S2: the compaction schedule

Intent: Old archives are compacted every night without anyone asking.

Spec: In internal/store/compact.go, add a nightly schedule that calls store.Compact for every archive older than 30 days. The tests go in internal/store/compact_test.go. Add a live check: run the schedule once against a sample archive and show it was compacted. Out of scope: the search index (S3).

### S3: the search index

Intent: The archive can be searched by name and date.

Spec: An index over archived files, a search call, tests, a live check. Out of scope: compaction.
