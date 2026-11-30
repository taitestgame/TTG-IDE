package capabilities

import "sync"

// Bounded UI observation cache. Never used to dispatch, retry, cancel or persist
// worker state. Each native producer remains separate from its owner acceptance.
type TaskObservationConsumer struct {
	mu     sync.Mutex
	latest map[string]TaskContractV1
	order  []string
}

func (c *TaskObservationConsumer) Accept(view TaskContractV1) bool {
	if view.Event == nil || view.Identity == nil || view.CanonicalTaskID != view.Identity.Key() || view.Event.TaskID != view.CanonicalTaskID || view.Event.AttemptID != view.AttemptID || view.Provenance == "legacy_partial" || view.Event.Epoch != TaskObservationEpoch() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest == nil {
		c.latest = map[string]TaskContractV1{}
	}
	key := view.CanonicalTaskID + "\x00" + view.Event.Producer
	old, exists := c.latest[key]
	var previous *TaskEvent
	if exists {
		previous = old.Event
	}
	ok, err := AcceptTaskEvent(previous, *view.Event)
	if err != nil || !ok {
		return false
	}
	if !exists {
		if len(c.order) >= 4096 {
			delete(c.latest, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, key)
	}
	// Freeze wire-owned slices/pointers; callers cannot mutate a retained view.
	c.latest[key] = cloneTaskView(view)
	return true
}
func cloneTaskView(v TaskContractV1) TaskContractV1 {
	if v.Identity != nil {
		x := *v.Identity
		v.Identity = &x
	}
	if v.Event != nil {
		x := *v.Event
		v.Event = &x
	}
	v.Receipts = append([]TaskReceipt(nil), v.Receipts...)
	v.Artifacts = append([]string(nil), v.Artifacts...)
	return v
}
func (c *TaskObservationConsumer) Snapshot() []TaskContractV1 {
	c.mu.Lock()
	defer c.mu.Unlock()
	owners := map[string]bool{}
	for _, v := range c.latest {
		if v.Identity != nil && v.Origin == v.Identity.Source {
			owners[v.CanonicalTaskID] = true
		}
	}
	views := make([]TaskContractV1, 0, 100)
	seen := map[string]bool{}
	for i := len(c.order) - 1; i >= 0 && len(views) < 100; i-- {
		v := c.latest[c.order[i]]
		if seen[v.CanonicalTaskID] {
			continue
		}
		if owners[v.CanonicalTaskID] && v.Identity != nil && v.Origin != v.Identity.Source {
			continue
		}
		views = append(views, cloneTaskView(v))
		seen[v.CanonicalTaskID] = true
	}
	return views
}
