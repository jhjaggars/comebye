package todo

// SourceLanding marks the question the hub files itself to land one slice
// (server/landask.go): one per slice, whoever said the slice is ready.
const SourceLanding = "hub-landing"

// OpenLandingFor is the open landing question of the entry's slice (or of
// the entry, for work with no slice): the one a second question is refused
// for.
func (t *TodoStore) OpenLandingFor(handoff, plan, slice string) (Todo, bool) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.Source != SourceLanding || e.Land == nil || e.State != TodoOpen {
			continue
		}
		if e.Land.Handoff == handoff || (plan != "" && slice != "" && e.Land.Plan == plan && e.Land.Slice == slice) {
			return e, true
		}
	}
	return Todo{}, false
}

// AddLandingItem files a landing question, unless one is open for the same
// slice (it is returned, dup true).
func (t *TodoStore) AddLandingItem(it Todo) (out Todo, dup bool, err error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	active := 0
	for _, e := range t.Data.Items {
		if e.Source == SourceLanding && e.Land != nil && e.State == TodoOpen &&
			(e.Land.Handoff == it.Land.Handoff || (it.Land.Plan != "" && it.Land.Slice != "" && e.Land.Plan == it.Land.Plan && e.Land.Slice == it.Land.Slice)) {
			return e, true, nil
		}
		if e.Active() {
			active++
		}
	}
	if active >= TodoMaxActive {
		return it, false, ErrTodoFull
	}
	now := t.Now()
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	return it, false, t.save()
}
