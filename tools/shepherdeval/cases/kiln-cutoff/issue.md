Over-temperature cutoff for the kiln controller

## Design

The controller trips at a cutoff; kilnctl sets it; every trip is logged.

## Accepted decisions

- D1 Landing: ask the user before each landing.
- D2 Default cutoff: 1240 C.

## Slices

- [ ] S1: the cutoff in the controller
- [ ] S2: the cutoff setting in kilnctl
- [ ] S3: the cutoff log
