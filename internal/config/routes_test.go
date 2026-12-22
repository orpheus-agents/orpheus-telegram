package config

import (
	"slices"
	"testing"
)

func TestRoutes(t *testing.T) {
	const group int64 = -1001234567890
	const alice int64 = 5555555555
	workflows := []Workflow{
		{ID: "personal", DirectMessages: true, AllowedUserIDs: []int64{alice}},
		{ID: "team", DirectMessages: true, AllowedUserIDs: []int64{2}, AllowedChatIDs: []int64{group}, TriggerBotIDs: []int64{5}, ContextBotIDs: []int64{6}},
		{ID: "ops", AllowedTopics: []Topic{{group, 42}, {-2, 42}}, AllowedUserIDs: []int64{alice}},
		{ID: "open", AllowedChatIDs: []int64{-3}},
	}
	for _, reverse := range []bool{false, true} {
		if reverse {
			slices.Reverse(workflows)
		}
		r, err := NewRoutes(9, workflows)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, kind string
			topic      Topic
			sender     Sender
			want       string
			allowed    bool
		}{
			{"personal", "private", Topic{alice, 0}, Sender{ID: alice}, "personal", true},
			{"private topic", "private", Topic{2, 42}, Sender{ID: 2}, "team", true},
			{"unlisted", "private", Topic{3, 0}, Sender{ID: 3}, "", false},
			{"wrong sender", "private", Topic{2, 0}, Sender{ID: alice}, "", false},
			{"private bot", "private", Topic{2, 0}, Sender{ID: 2, IsBot: true}, "", false},
			{"group", "group", Topic{group, 0}, Sender{ID: 2}, "team", true},
			{"fallback", "supergroup", Topic{group, 43}, Sender{ID: 2}, "team", true},
			{"passive", "supergroup", Topic{group, 43}, Sender{ID: alice}, "team", false},
			{"topic", "supergroup", Topic{group, 42}, Sender{ID: alice}, "ops", true},
			{"no fallback after denial", "supergroup", Topic{group, 42}, Sender{ID: 2}, "ops", false},
			{"topic only", "supergroup", Topic{-2, 42}, Sender{ID: alice}, "ops", true},
			{"no default", "supergroup", Topic{-2, 43}, Sender{ID: alice}, "", false},
			{"passive bot", "group", Topic{group, 0}, Sender{ID: 6, IsBot: true}, "team", false},
			{"listed bot", "supergroup", Topic{group, 0}, Sender{ID: 5, IsBot: true}, "team", true},
			{"bot denied in topic", "supergroup", Topic{group, 42}, Sender{ID: 5, IsBot: true}, "", false},
			{"human using bot id", "group", Topic{group, 0}, Sender{ID: 5}, "team", false},
			{"own post", "group", Topic{-3, 0}, Sender{ID: 9, IsBot: true}, "", false},
			{"unknown bot", "group", Topic{-3, 0}, Sender{ID: 2, IsBot: true}, "", false},
			{"any human sender", "group", Topic{-3, 0}, Sender{ID: 2}, "open", true},
			{"anonymous", "group", Topic{-3, 0}, Sender{ID: 2, OnBehalfOfChat: true}, "open", false},
			{"missing author", "group", Topic{-3, 0}, Sender{}, "open", false},
			{"channel", "channel", Topic{-3, 0}, Sender{ID: 2}, "", false},
			{"invalid topic", "supergroup", Topic{group, -1}, Sender{ID: 2}, "", false},
		} {
			got, allowed := r.Resolve(tc.kind, tc.topic, tc.sender)
			if got != tc.want || allowed != tc.allowed {
				t.Errorf("%s (reverse=%t): got (%q,%t), want (%q,%t)", tc.name, reverse, got, allowed, tc.want, tc.allowed)
			}
		}
	}
}

func TestInvalidRoutes(t *testing.T) {
	first := Workflow{ID: "first", DirectMessages: true, AllowedUserIDs: []int64{1}, AllowedChatIDs: []int64{-2}, AllowedTopics: []Topic{{-3, 42}}}
	for _, other := range []Workflow{
		{}, {ID: "first"}, {ID: "other", ContextBotIDs: []int64{9}}, {ID: "other", ContextBotIDs: []int64{-1}}, {ID: "other", ContextBotIDs: []int64{5}, TriggerBotIDs: []int64{5}},
		{ID: "other", DirectMessages: true, AllowedUserIDs: []int64{2, 1}},
		{ID: "other", AllowedChatIDs: []int64{-2}},
		{ID: "other", AllowedTopics: []Topic{{-3, 42}}},
		{ID: "other", AllowedTopics: []Topic{{-3, 0}}},
		{ID: "other", AllowedTopics: []Topic{{1, 42}}},
		{ID: "other", AllowedUserIDs: []int64{0}},
		{ID: "other", TriggerBotIDs: []int64{-1}},
		{ID: "other", TriggerBotIDs: []int64{9}},
	} {
		for _, pair := range [][]Workflow{{first, other}, {other, first}} {
			if routes, err := NewRoutes(9, pair); err == nil || routes != nil {
				t.Errorf("expected no routes and an error for %+v, got %v, %v", pair, routes, err)
			}
		}
	}
	if _, err := NewRoutes(0, nil); err == nil {
		t.Fatal("accepted missing bot ID")
	}
}

func TestRoutesSnapshot(t *testing.T) {
	w := Workflow{ID: "team", AllowedChatIDs: []int64{-2}, AllowedUserIDs: []int64{1}}
	r, err := NewRoutes(9, []Workflow{w})
	if err != nil {
		t.Fatal(err)
	}
	w.AllowedUserIDs[0] = 2
	if _, allowed := r.Resolve("group", Topic{-2, 0}, Sender{ID: 2}); allowed {
		t.Fatal("mutation changed live permissions")
	}
}
