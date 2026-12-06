package models

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Chat represents a conversation thread (1:1 or group)
type Chat struct {
	GUID           string   `json:"guid"`
	DisplayName    string   `json:"displayName"`
	ChatIdentifier string   `json:"chatIdentifier"` // phone number, email, or group ID
	Participants   []Handle `json:"participants"`
	LastMessage    *Message `json:"lastMessage"`
	UnreadCount    int      `json:"unreadCount"`
	// UnknownSender marks a chat Messages files under Unknown Senders —
	// someone not in contacts, which in practice is mostly banks, delivery
	// notices and one-time codes. BlueBubbles calls it isFiltered.
	UnknownSender    bool   `json:"isFiltered"`
	HasNewMessage    bool   `json:"-"` // Set when a new WS message arrives for this chat
	LastMessageText  string `json:"-"` // Preview of latest message (not from API)
	LastMessageTime  int64  `json:"-"` // Milliseconds epoch of latest message preview
	LocalDisplayName string `json:"-"` // local user alias
	// ShortName is the name without what tells it apart from chats on other
	// networks — a Slack channel without its workspace in front, when more
	// than one is connected. Empty when there is nothing to leave out.
	ShortName string `json:"-"`
}

// IsGroup returns true when the chat has more than one participant (group chat).
func (c *Chat) IsGroup() bool {
	return len(c.Participants) > 1
}

// NameInNetwork is the chat's name where its network is already plain, as
// under a chat list header that names it: the user's alias if there is one,
// else the short name, else the full one.
func (c *Chat) NameInNetwork() string {
	if strings.TrimSpace(c.LocalDisplayName) == "" && c.ShortName != "" {
		return c.ShortName
	}
	return c.GetDisplayName()
}

// GetDisplayName returns a suitable name for the chat
func (c *Chat) GetDisplayName() string {
	if strings.TrimSpace(c.LocalDisplayName) != "" {
		return c.LocalDisplayName
	}
	// For 1:1 chats, try to use contact name from participants first
	if len(c.Participants) == 1 && c.Participants[0].DisplayName != "" {
		return c.Participants[0].DisplayName
	}
	// For groups, prefer a stable participant-based label over generic group metadata.
	if c.IsGroup() {
		if names := c.participantNames(); len(names) > 0 {
			if len(names) > 3 {
				return strings.Join(names[:3], ", ") + " +" + strconv.Itoa(len(names)-3)
			}
			return strings.Join(names, ", ")
		}
	}
	// Then try the chat's own display name (for group chats)
	if c.DisplayName != "" {
		return c.DisplayName
	}
	// Fall back to chat identifier (phone/email)
	if c.ChatIdentifier != "" {
		return c.ChatIdentifier
	}
	// Last resort: use participant's address
	if len(c.Participants) > 0 && c.Participants[0].Address != "" {
		return c.Participants[0].Address
	}
	return "Unknown"
}

func (c *Chat) participantNames() []string {
	seen := make(map[string]struct{}, len(c.Participants))
	names := make([]string, 0, len(c.Participants))
	for _, participant := range c.Participants {
		name := strings.TrimSpace(participant.DisplayName)
		if name == "" {
			name = strings.TrimSpace(participant.Address)
		}
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		names = append(names, name)
	}
	return names
}

// Handle represents a contact (phone/email)
type Handle struct {
	Address     string `json:"address"`
	DisplayName string `json:"firstName"`
}

// Message represents a single iMessage
type Message struct {
	GUID                  string         `json:"guid"`
	Text                  string         `json:"text"`
	IsFromMe              bool           `json:"isFromMe"`
	DateCreated           int64          `json:"dateCreated"` // milliseconds epoch
	Handle                *Handle        `json:"handle"`      // nil when isFromMe=true
	Attachments           []Attachment   `json:"attachments"`
	AssociatedMessageGUID string         `json:"associatedMessageGuid"`
	AssociatedMessageType string         `json:"associatedMessageType"`
	ChatGUID              string         `json:"-"` // injected after parse
	ReactionCounts        map[string]int `json:"-"` // folded tapbacks for rendering
	Pending               bool           `json:"-"` // local optimistic outgoing not yet confirmed
	LinkPreviews          []LinkPreview  `json:"linkPreviews,omitempty"`

	// Format says how Text marks emphasis; the zero value is plain text.
	Format TextFormat `json:"format,omitempty"`
	// Accents are the stretches of Text an app sent as attachments, which
	// get a coloured bar beside them the way Slack draws one. In order, not
	// overlapping.
	Accents []Accent `json:"accents,omitempty"`

	// ReplyToGUID is the message this one answers, when it is a reply.
	// BlueBubbles calls it the thread originator: an iMessage reply to a
	// reply names the message the thread started from, as a Slack reply
	// names its thread's root.
	ReplyToGUID string `json:"threadOriginatorGuid,omitempty"`
	// ReplyQuote is the stretch of the answered message the sender quoted,
	// when they picked one rather than answering all of it (Telegram).
	ReplyQuote string `json:"replyQuote,omitempty"`
	// RepliesToMe says the answered message is the user's own. A backend
	// sets it when it knows without having the message at hand — Slack
	// names the thread's author on every reply — because the answered
	// message is often too old to be loaded.
	RepliesToMe bool `json:"repliesToMe,omitempty"`
}

// TextFormat names the markup a message's text is written in. The marks stay
// in Text — it is what was sent, and what an optimistic copy is matched
// against — and the renderer draws them as styles.
type TextFormat string

// FormatMrkdwn is Slack's markup: *bold*, _italic_, ~strike~, `code`,
// ```preformatted``` and "> " quotes.
const FormatMrkdwn TextFormat = "mrkdwn"

// Accent covers Text[Start:End], byte offsets.
type Accent struct {
	Start int `json:"start"`
	End   int `json:"end"`
	// Color is "#rrggbb", or empty for the neutral bar Slack draws when
	// the app chose none.
	Color string `json:"color,omitempty"`
}

type LinkPreview struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	AuthorName  string `json:"authorName,omitempty"`
	Description string `json:"description,omitempty"`
	SiteName    string `json:"siteName,omitempty"`
	ImageURL    string `json:"imageUrl,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// ParsedTime returns the message creation time
func (m *Message) ParsedTime() time.Time {
	return time.UnixMilli(m.DateCreated)
}

// Attachment for image/file support
type Attachment struct {
	GUID       string `json:"guid"`
	MimeType   string `json:"mimeType"`
	FileName   string `json:"transferName"`
	URL        string `json:"url"`
	Path       string `json:"path"`
	PathOnDisk string `json:"originalPath"`

	// TotalBytes is the file's size when the backend knows it before a
	// download, as BlueBubbles and Telegram documents do; zero otherwise.
	TotalBytes int64 `json:"totalBytes,omitempty"`

	// SourceURL is where the owning backend fetches the bytes, when that is
	// not something the system opener could do itself. Slack file URLs need
	// the workspace token, so they live here and never in URL — URL is handed
	// straight to the browser.
	SourceURL string `json:"sourceUrl,omitempty"`
}

// WSEvent is the envelope for WebSocket frames from BlueBubbles
type WSEvent struct {
	Type string          `json:"type"` // "new-message", "updated-message", etc.
	Data json.RawMessage `json:"data"`
}
