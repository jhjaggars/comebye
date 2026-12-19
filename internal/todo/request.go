package todo

// Items for requests: what a streamed agent waits on, by the request's own
// id (Todo.Dialog.Request). The hub files one per request, and none of the
// hub's caps on its guesses apply: a request is data, not a guess.

// WantsRequest reports whether the request with key still needs an item:
// none was filed, or the hub itself dropped the one that was (it thought the
// agent had moved on: a host out of sight, a comebye that was starting).
func (t *TodoStore) WantsRequest(key string) bool {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, e := range t.Data.Items {
		if e.AutoKey == key {
			return hubDropped(e)
		}
	}
	return true
}

func hubDropped(e Todo) bool { return e.State == TodoDropped && e.ClosedBy == AutoCreator }

// FileRequest stores the item of a request (AutoKey its key), or opens the
// one the hub dropped again. An item a person closed stays closed
// (ErrAutoDup).
func (t *TodoStore) FileRequest(it Todo) (Todo, error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	now := t.Now()
	active := 0
	for i := range t.Data.Items {
		e := &t.Data.Items[i]
		if e.AutoKey == it.AutoKey {
			if !hubDropped(*e) {
				return *e, ErrAutoDup
			}
			e.State, e.ClosedBy, e.ClosedAt, e.DropReason, e.UpdatedAt = TodoOpen, "", nil, "", now
			e.Dialog = it.Dialog
			return *e, t.save()
		}
		if e.Active() {
			active++
		}
	}
	if active >= TodoMaxActive {
		return it, ErrTodoFull
	}
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	return it, t.save()
}

// RequestAnswered records that the user answered the request id, in To do
// or in the agent's chat, and closes its item done; text words the answer
// from the item. The item may just have been dropped by the hub, which saw
// the request go first. found is false when the request has no such item.
func (t *TodoStore) RequestAnswered(id, by string, text func(Todo) string) (out Todo, found bool, err error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for i := range t.Data.Items {
		e := &t.Data.Items[i]
		if id == "" || e.RequestID() != id || (!e.Active() && !hubDropped(*e)) {
			continue
		}
		now := t.Now()
		e.Answer = &TodoAnswer{Text: text(*e), By: by, Via: "dialog", At: now}
		e.State, e.ClosedBy, e.ClosedAt, e.DropReason, e.Notice, e.UpdatedAt = TodoDone, by, &now, "", nil, now
		return *e, true, t.save()
	}
	return Todo{}, false, nil
}
