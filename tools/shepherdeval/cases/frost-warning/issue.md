Frost warning on the orchard dashboard

## Design

The server computes tonight's low against a threshold and the dashboard shows a card when it is below it.

## Accepted decisions

- D1 Landing: ask the user before each landing.
- D2 Frost threshold: 2 degrees C.

## Slices

- [ ] S1: the frost endpoint (GET /api/frost)
- [ ] S2: the dashboard card
