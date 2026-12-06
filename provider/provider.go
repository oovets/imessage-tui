// Package provider is the seam between the UI and the chat backends behind it.
//
// The TUI knows conversations by GUID and nothing else. Which backend a GUID
// belongs to is *derived* from its prefix (see Registry) rather than stored on
// the chat, so the two can never drift and chats restored from the message
// cache need no migration. iMessage GUIDs arrive from BlueBubbles unprefixed
// and are the default route; every other backend adds a prefix.
package provider

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"

	"github.com/oovets/imessage-tui/models"
)

// Provider is one chat backend. The interface holds only what every backend
// can do — anything optional is a separate interface below, so a backend that
// cannot rename a conversation simply does not implement ChatEditor instead of
// returning "unsupported" at runtime.
type Provider interface {
	// ID identifies this backend for logs and error messages, e.g. "imessage"
	// or "slack:acme".
	ID() string

	Chats(limit int) ([]models.Chat, error)
	Messages(chatGUID string, limit int) ([]models.Message, error)

	// Send delivers text to a chat. echoGUID is the GUID the UI already gave
	// its optimistic copy: a backend that can carry it through gets the echo
	// reconciled by GUID instead of by fingerprint. Backends that cannot may
	// ignore it.
	Send(chatGUID, text, replyToGUID, echoGUID string) error

	React(chatGUID, messageGUID, reaction string) error
	MarkRead(chatGUID string) error
}

// ChatEditor is implemented by backends whose conversations can be renamed or
// deleted from the client. iMessage can; Slack cannot.
type ChatEditor interface {
	DeleteChat(chatGUID string) error
	RenameChat(chatGUID, displayName string) error
}

// AttachmentStore is implemented by backends that can hand back the bytes of an
// attachment whose URL is not fetchable on its own — Slack's file URLs need
// the workspace token, and BlueBubbles attachments are addressed by GUID.
//
// The whole attachment is passed rather than its GUID: which field addresses
// the file is the backend's business, and a Slack attachment is reached by the
// URL it carries, not by an id the server would have to look up again.
type AttachmentStore interface {
	// DownloadAttachment returns the attachment's bytes and its MIME type.
	DownloadAttachment(att models.Attachment) ([]byte, string, error)
}

// AttachmentStreamer is implemented by backends that can write an attachment
// out as it arrives and give up once it passes a size limit, where
// AttachmentStore buffers the whole file first. A client that keeps videos or
// documents of any size needs it: buffered, a 2 GB video is 2 GB of memory.
type AttachmentStreamer interface {
	// StreamAttachment writes the attachment to w and returns its MIME type.
	// A limit above zero caps the bytes written: past it, or when the size is
	// known up front to exceed it, the error is ErrAttachmentTooLarge.
	// Cancelling ctx stops the transfer.
	StreamAttachment(ctx context.Context, att models.Attachment, w io.Writer, limit int64) (string, error)
}

// ErrAttachmentTooLarge reports an attachment over the limit a caller gave.
var ErrAttachmentTooLarge = errors.New("attachment is larger than the limit")

// ChatPhotoer is implemented by backends that know a picture for a chat: the
// person's profile photo in a one-to-one chat, the group's photo otherwise.
type ChatPhotoer interface {
	// ChatPhotoID names the chat's current photo, or is empty when it has
	// none or none has been seen yet. It changes when the photo does, so a
	// client can keep what it downloaded until then. It makes no request.
	ChatPhotoID(chatGUID string) string
	// ChatPhoto writes a small version of the chat's current photo to w and
	// returns its MIME type, or ErrNoChatPhoto. A limit above zero caps the
	// bytes written as for StreamAttachment.
	ChatPhoto(ctx context.Context, chatGUID string, w io.Writer, limit int64) (string, error)
}

// ErrNoChatPhoto reports a chat without a photo.
var ErrNoChatPhoto = errors.New("chat has no photo")

// LinkPreviewer is implemented by backends that can resolve a URL into preview
// metadata. iMessage routes this through the BlueBubbles server.
type LinkPreviewer interface {
	LinkPreview(rawURL string) (models.LinkPreview, error)
}

// Threader is implemented by backends whose messages can carry a thread that
// is read apart from the conversation it was posted in. Slack's can.
//
// A thread is a conversation of its own: the chat returned here goes in a
// pane like any other, and Messages, Send and MarkRead take its GUID.
type Threader interface {
	// Thread returns the conversation for the thread that messageGUID starts
	// or replies in. Any message can start one, so a message without replies
	// opens an empty thread. A thread's own GUID resolves to that thread,
	// which is how a pane showing one comes back after a restart.
	Thread(messageGUID string) (models.Chat, error)
}

// Labeler is implemented by backends that can name themselves for the user —
// the chat list groups and filters conversations by this label. A backend
// without it is shown under its ID.
type Labeler interface {
	Label() string
}

// BufferNamer is implemented by backends that can name a conversation the way
// WeeChat names a buffer — plugin.server.target, such as irc.libera.#go.
// That name is what /filter and /ignore match against, so the UI can scope a
// filter to a network or a channel without ever reading a GUID. A backend
// without it has no buffer name, and no filter reaches its chats.
type BufferNamer interface {
	BufferName(chatGUID string) string
}

// NickNetwork is implemented by backends whose people are known by nick, as
// on IRC. Such a chat is drawn the way IRC clients draw one: every line names
// its nick, in that nick's colour, from the first line on and in one-to-one
// conversations too; a nick mentioned in a message takes its owner's colour;
// and the user's own nick is highlighted where someone else writes it.
//
// SelfNick is the user's nick in the conversation, or "" when chatGUID is
// not one of this backend's. A nick can change while connected, which is why
// the UI asks per chat rather than once.
type NickNetwork interface {
	SelfNick(chatGUID string) string
}

// NickLister is implemented by backends that know who is in a conversation
// by nick — a channel's members — for nick completion. Nicks leaves the user
// out. A backend without it completes only the nicks that have spoken.
type NickLister interface {
	Nicks(chatGUID string) []string
}

// EventKind is what happened to a message, normalized across backends.
type EventKind int

const (
	// EventUnknown is anything the UI has no reaction to. Providers may emit
	// it rather than filtering, so the stream stays a faithful record.
	EventUnknown EventKind = iota
	// EventNewMessage is a message that has not been seen before.
	EventNewMessage
	// EventUpdatedMessage is a change to an existing message: a reaction, an
	// edit. It must not mark a chat unread or reorder the list.
	EventUpdatedMessage
)

// Event is one realtime update. Providers translate their own wire format into
// this and keep the format to themselves — the alternative, having every
// backend imitate BlueBubbles' JSON, buys a smaller diff once and a lie
// afterwards.
type Event struct {
	Kind     EventKind
	ChatGUID string
	Message  models.Message
}

// Stream is a backend's realtime feed. All four channels stay open for the
// lifetime of the stream; a closed channel means the feed is finished.
//
// Reconnected and Overflowed exist because both are recoverable data loss: the
// UI resyncs every known chat rather than silently missing messages.
type Stream interface {
	// Connect opens the feed. It is called once, before the channels are read.
	Connect() error
	// Events carries message activity.
	Events() <-chan Event
	// Reconnected fires after the feed came back from a drop.
	Reconnected() <-chan struct{}
	// Disconnected fires when the feed drops.
	Disconnected() <-chan struct{}
	// Overflowed fires when the feed had to drop events to keep up.
	Overflowed() <-chan struct{}
}

// Registry maps a chat GUID to the backend that owns it.
//
// Routing is by prefix and nothing else. A backend registered with the empty
// prefix owns every GUID that matches no other prefix — that is iMessage,
// whose GUIDs come from BlueBubbles as they are.
type Registry struct {
	fallback Provider
	prefixes []prefixRoute
}

type prefixRoute struct {
	prefix   string
	provider Provider
}

// NewRegistry returns a registry whose unprefixed route is fallback. A nil
// fallback is allowed: it makes For return nil for unprefixed GUIDs, which is
// what the UI already handles for a backend that is not configured.
func NewRegistry(fallback Provider) *Registry {
	return &Registry{fallback: fallback}
}

// Register routes GUIDs starting with prefix to p. The prefix must be
// non-empty — the unprefixed route is the fallback passed to NewRegistry.
// Registering a nil provider, or an empty prefix, is a no-op.
func (r *Registry) Register(prefix string, p Provider) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || p == nil {
		return
	}
	r.prefixes = append(r.prefixes, prefixRoute{prefix: prefix, provider: p})
}

// For returns the backend owning chatGUID, or nil when none is configured.
func (r *Registry) For(chatGUID string) Provider {
	if r == nil {
		return nil
	}
	for _, route := range r.prefixes {
		if strings.HasPrefix(chatGUID, route.prefix) {
			return route.provider
		}
	}
	return r.fallback
}

// Label names the backend owning chatGUID for the user: its Labeler label, or
// its ID when it has none. Empty when no backend owns the GUID.
func (r *Registry) Label(chatGUID string) string {
	return LabelOf(r.For(chatGUID))
}

// BufferName is the WeeChat-style name of a conversation, from the backend
// that owns it, or "" when that backend has none.
func (r *Registry) BufferName(chatGUID string) string {
	if namer, ok := r.For(chatGUID).(BufferNamer); ok {
		return namer.BufferName(chatGUID)
	}
	return ""
}

// SelfNick is the user's nick in a conversation on a NickNetwork backend, or
// "" for a chat whose backend does not know people by nick.
func (r *Registry) SelfNick(chatGUID string) string {
	if network, ok := r.For(chatGUID).(NickNetwork); ok {
		return network.SelfNick(chatGUID)
	}
	return ""
}

// Nicks are the people in a conversation, from a NickLister backend, or nil.
func (r *Registry) Nicks(chatGUID string) []string {
	if lister, ok := r.For(chatGUID).(NickLister); ok {
		return lister.Nicks(chatGUID)
	}
	return nil
}

// Labels returns every backend's label in registry order, fallback first, so
// a list grouped by backend is ordered the same way on every load.
func (r *Registry) Labels() []string {
	all := r.All()
	labels := make([]string, 0, len(all))
	for _, p := range all {
		labels = append(labels, LabelOf(p))
	}
	return labels
}

// LabelOf names a backend for the user: its Labeler label, or its ID.
func LabelOf(p Provider) string {
	if p == nil {
		return ""
	}
	if l, ok := p.(Labeler); ok {
		if label := strings.TrimSpace(l.Label()); label != "" {
			return label
		}
	}
	return p.ID()
}

// All returns every registered backend, fallback first. Used for the fan-out
// that loads the chat list.
func (r *Registry) All() []Provider {
	if r == nil {
		return nil
	}
	all := make([]Provider, 0, len(r.prefixes)+1)
	if r.fallback != nil {
		all = append(all, r.fallback)
	}
	for _, route := range r.prefixes {
		all = append(all, route.provider)
	}
	return all
}

// Merge fans several streams into one, so the UI reads a single feed no matter
// how many backends are connected. Nil streams are skipped; merging nothing
// returns nil, which the app treats as "no realtime".
func Merge(streams ...Stream) Stream {
	live := make([]Stream, 0, len(streams))
	for _, stream := range streams {
		if stream != nil {
			live = append(live, stream)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	default:
		return &merged{
			streams:      live,
			events:       make(chan Event, 64*len(live)),
			reconnected:  make(chan struct{}, 4*len(live)),
			disconnected: make(chan struct{}, 4*len(live)),
			overflowed:   make(chan struct{}, 4*len(live)),
		}
	}
}

type merged struct {
	streams      []Stream
	events       chan Event
	reconnected  chan struct{}
	disconnected chan struct{}
	overflowed   chan struct{}
}

// Connect starts every stream and fails only when they all do. One backend
// being unreachable must not cost the user realtime on the others.
func (m *merged) Connect() error {
	var (
		errs []error
		live int
	)
	for _, stream := range m.streams {
		if err := stream.Connect(); err != nil {
			errs = append(errs, err)
			continue
		}
		live++
		go forward(stream.Events(), m.events)
		go signal(stream.Reconnected(), m.reconnected)
		go signal(stream.Disconnected(), m.disconnected)
		go signal(stream.Overflowed(), m.overflowed)
	}
	if live == 0 && len(errs) > 0 {
		return errors.Join(errs...)
	}
	for _, err := range errs {
		log.Printf("[provider] realtime stream failed to connect: %v", err)
	}
	return nil
}

// forward copies events until the source closes. The merged channel is never
// closed: one backend finishing must not tell the UI the whole feed is over.
func forward(src <-chan Event, dst chan<- Event) {
	for event := range src {
		dst <- event
	}
}

func signal(src <-chan struct{}, dst chan<- struct{}) {
	for range src {
		select {
		case dst <- struct{}{}:
		default:
			// The UI reacts to these by resyncing every chat, so a second
			// signal while one is already queued would only duplicate work.
		}
	}
}

func (m *merged) Events() <-chan Event          { return m.events }
func (m *merged) Reconnected() <-chan struct{}  { return m.reconnected }
func (m *merged) Disconnected() <-chan struct{} { return m.disconnected }
func (m *merged) Overflowed() <-chan struct{}   { return m.overflowed }
