package eventbus

import (
	"sync"
	"testing"
	"time"
)

func TestSubscribeAndPublish(t *testing.T) {
	bus := New()
	got := make(chan Event, 2)
	bus.Subscribe("chore.occurrence.completed", func(e Event) { got <- e })
	bus.Publish(Event{Topic: "chore.occurrence.completed", SpaceID: 7, RefURI: "chore_occurrence:42", Data: map[string]int{"points": 10}})

	select {
	case e := <-got:
		if e.SpaceID != 7 || e.RefURI != "chore_occurrence:42" {
			t.Fatalf("payload broken: %+v", e)
		}
		if e.OccurredAt.IsZero() {
			t.Fatal("OccurredAt must be filled")
		}
	case <-time.After(time.Second):
		t.Fatal("event not delivered")
	}
}

func TestTopicValidation(t *testing.T) {
	bus := New()
	for _, bad := range []string{
		"", "chore", "chore.done", "Chore.x.y", "chore.x.y.z",
		"chore..done", ".chore.done", "chore.done.", "chore.done ",
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("topic %q must panic at subscribe", bad)
				}
			}()
			bus.Subscribe(bad, func(Event) {})
		}()
	}
}

func TestPanicIsolation(t *testing.T) {
	bus := New()
	var hits int
	var mu sync.Mutex
	bus.Subscribe("points.reward.approved", func(Event) { panic("bad subscriber") })
	bus.Subscribe("points.reward.approved", func(Event) {
		mu.Lock()
		hits++
		mu.Unlock()
	})
	bus.Publish(Event{Topic: "points.reward.approved"})
	bus.Publish(Event{Topic: "points.reward.approved"})
	mu.Lock()
	defer mu.Unlock()
	if hits != 2 {
		t.Fatalf("healthy subscriber got %d of 2 events", hits)
	}
}

func TestSubscribeAll(t *testing.T) {
	bus := New()
	var topics []string
	var mu sync.Mutex
	bus.SubscribeAll(func(e Event) {
		mu.Lock()
		topics = append(topics, e.Topic)
		mu.Unlock()
	})
	bus.Publish(Event{Topic: "lists.item.updated"})
	bus.Publish(Event{Topic: "chore.occurrence.completed"})
	mu.Lock()
	defer mu.Unlock()
	if len(topics) != 2 || topics[0] != "lists.item.updated" || topics[1] != "chore.occurrence.completed" {
		t.Fatalf("wildcard delivery broken: %v", topics)
	}
}

func TestPublishUnknownTopicDropped(t *testing.T) {
	// 发布没人订阅的 topic 是正常业务（时间线可能也没有），不应 panic。
	bus := New()
	bus.Publish(Event{Topic: "meals.plan.changed"})
}

func TestConcurrentPublish(t *testing.T) {
	bus := New()
	var mu sync.Mutex
	count := 0
	bus.Subscribe("lists.item.updated", func(Event) {
		mu.Lock()
		count++
		mu.Unlock()
	})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bus.Publish(Event{Topic: "lists.item.updated"})
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if count != 50 {
		t.Fatalf("lost events: %d of 50", count)
	}
}
