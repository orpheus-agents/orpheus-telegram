// Package config defines workflow settings and routing rules.
package config

import (
	"fmt"
	"slices"
)

type Topic struct {
	ChatID  int64 `yaml:"chat_id"`
	TopicID int64 `yaml:"topic_id"`
}

// Routes belongs to one bot identified by getMe, even when several token
// environment variables resolve to that bot.
type Routes struct {
	botID  int64
	direct map[int64]string
	groups map[Topic]groupRoute
}

type groupRoute struct {
	workflow                 string
	users, bots, contextBots []int64
}

func NewRoutes(botID int64, workflows []Workflow) (*Routes, error) {
	if botID <= 0 {
		return nil, fmt.Errorf("invalid bot ID %d", botID)
	}
	r := &Routes{botID: botID, direct: make(map[int64]string), groups: make(map[Topic]groupRoute)}
	seen := make(map[string]bool)
	for _, w := range workflows {
		if w.ID == "" || seen[w.ID] {
			return nil, fmt.Errorf("missing or duplicate workflow ID %q", w.ID)
		}
		seen[w.ID] = true
		for _, user := range w.AllowedUserIDs {
			if user <= 0 {
				return nil, fmt.Errorf("workflow %q: invalid user ID %d", w.ID, user)
			}
			if w.DirectMessages {
				if other, ok := r.direct[user]; ok {
					return nil, fmt.Errorf("direct messages for user %d routed to both %q and %q", user, other, w.ID)
				}
				r.direct[user] = w.ID
			}
		}
		for _, bot := range w.TriggerBotIDs {
			if bot <= 0 || bot == botID {
				return nil, fmt.Errorf("workflow %q: invalid trigger bot ID %d", w.ID, bot)
			}
		}
		for _, id := range w.ContextBotIDs {
			if id <= 0 || id == botID || slices.Contains(w.TriggerBotIDs, id) {
				return nil, fmt.Errorf("workflow %q: invalid or conflicting context bot ID %d", w.ID, id)
			}
		}
		route := groupRoute{w.ID, slices.Clone(w.AllowedUserIDs), slices.Clone(w.TriggerBotIDs), slices.Clone(w.ContextBotIDs)}
		for _, chat := range w.AllowedChatIDs {
			if err := r.add(Topic{ChatID: chat}, route); err != nil {
				return nil, err
			}
		}
		for _, topic := range w.AllowedTopics {
			if topic.TopicID <= 0 {
				return nil, fmt.Errorf("workflow %q: invalid topic ID %d", w.ID, topic.TopicID)
			}
			if err := r.add(topic, route); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

func (r *Routes) add(topic Topic, route groupRoute) error {
	if topic.ChatID >= 0 {
		return fmt.Errorf("workflow %q: invalid group ID %d", route.workflow, topic.ChatID)
	}
	if other, ok := r.groups[topic]; ok {
		return fmt.Errorf("chat %d topic %d routed to both %q and %q", topic.ChatID, topic.TopicID, other.workflow, route.workflow)
	}
	r.groups[topic] = route
	return nil
}

// Sender describes the current sender, regardless of the forwarded origin.
// Telegram may supply a synthetic user when sending on behalf of a chat.
type Sender struct {
	ID             int64
	IsBot          bool
	OnBehalfOfChat bool
}

// Resolve returns the workflow that may collect context and whether the
// sender may invoke the agent. An empty workflow excludes the message.
func (r *Routes) Resolve(chatType string, topic Topic, sender Sender) (workflow string, allowed bool) {
	identified := sender.ID > 0 && sender.ID != r.botID && !sender.OnBehalfOfChat
	if topic.TopicID < 0 {
		return "", false
	}
	switch chatType {
	case "private":
		if !identified || sender.IsBot || sender.ID != topic.ChatID {
			return "", false
		}
		workflow, allowed = r.direct[sender.ID]
		return workflow, allowed
	case "group", "supergroup":
		route, ok := r.groups[topic]
		if !ok {
			route = r.groups[Topic{ChatID: topic.ChatID}]
		}
		if sender.IsBot {
			if !identified {
				return "", false
			}
			if slices.Contains(route.bots, sender.ID) {
				return route.workflow, true
			}
			if !slices.Contains(route.contextBots, sender.ID) {
				return "", false
			}
			return route.workflow, false
		}
		if route.workflow == "" || !identified {
			return route.workflow, false
		}
		return route.workflow, len(route.users) == 0 || slices.Contains(route.users, sender.ID)
	default:
		return "", false
	}
}
