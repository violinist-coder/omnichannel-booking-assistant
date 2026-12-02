package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/messaging"
)

// ParseWhatsApp normalises a WhatsApp webhook delivery into messages.
//
// A delivery can carry several entries and several changes, and most carry no
// customer message at all: delivery receipts and read receipts arrive on the
// same webhook. Those yield nothing and are not failures.
func ParseWhatsApp(body []byte, receivedAt time.Time) ([]messaging.Envelope, error) {
	return parseWhatsAppForNumber(body, receivedAt, "")
}

func parseWhatsAppForNumber(body []byte, receivedAt time.Time, phoneNumberID string) ([]messaging.Envelope, error) {
	var u update
	if err := json.Unmarshal(body, &u); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformedUpdate, err)
	}
	if u.Object != "whatsapp_business_account" {
		return nil, nil
	}

	var envelopes []messaging.Envelope

	for _, e := range u.Entry {
		for _, c := range e.Changes {
			if c.Field != "messages" {
				continue
			}
			if phoneNumberID != "" && c.Value.Metadata.PhoneNumberID != phoneNumberID {
				continue
			}
			// Names of the sender, keyed by their WhatsApp id. WhatsApp sends
			// the profile name separately from the message.
			names := make(map[string]string, len(c.Value.Contacts))
			for _, contact := range c.Value.Contacts {
				names[contact.WaID] = contact.Profile.Name
			}

			for _, m := range c.Value.Messages {
				envelope, err := whatsAppEnvelope(m, names[m.From], receivedAt)
				if err != nil {
					return nil, err
				}
				envelopes = append(envelopes, envelope)
			}
		}
	}

	return envelopes, nil
}

func whatsAppEnvelope(
	m inboundMessage,
	profileName string,
	receivedAt time.Time,
) (messaging.Envelope, error) {
	if m.From == "" || m.ID == "" {
		return messaging.Envelope{}, fmt.Errorf("%w: message has no sender or id", ErrMalformedUpdate)
	}

	// Do not invent a fresh service window for a missing or invalid timestamp.
	// The handler acknowledges such events without running the assistant.
	var sentAt time.Time
	if seconds, err := strconv.ParseInt(m.Timestamp, 10, 64); err == nil && seconds > 0 {
		sentAt = time.Unix(seconds, 0).UTC()
	}

	envelope := messaging.Envelope{
		Provider:          messaging.ProviderWhatsApp,
		ExternalMessageID: m.ID,
		ExternalUserID:    m.From,

		// The customer's own number is the conversation: WhatsApp has no
		// separate thread identifier.
		ExternalThreadID: m.From,

		SentAt:     sentAt,
		ReceivedAt: receivedAt,
		Sender:     messaging.Sender{DisplayName: profileName},
		Content:    whatsAppContent(m),
	}

	if m.Interactive != nil {
		payload := m.Interactive.ListReply.ID
		if m.Interactive.Type == "button_reply" {
			payload = m.Interactive.ButtonReply.ID
		}
		token, label := decodeChoice(payload)
		envelope.ChoiceMessageID = token
		envelope.Content = messaging.Content{Type: messaging.ContentTypeText, Text: label}
	}
	if err := envelope.Validate(); err != nil {
		return messaging.Envelope{}, fmt.Errorf("%w: %w", ErrMalformedUpdate, err)
	}
	return envelope, nil
}

// whatsAppContent classifies what the customer sent. A caption is treated as
// text, because a photo captioned "can I book this?" carries the request in the
// caption.
func whatsAppContent(m inboundMessage) messaging.Content {
	if m.Text.Body != "" {
		return messaging.Content{Type: messaging.ContentTypeText, Text: m.Text.Body}
	}
	for _, audio := range []*media{m.Voice, m.Audio} {
		if audio != nil {
			return messaging.Content{Type: messaging.ContentTypeAudio, Description: "voice message", Audio: &messaging.Audio{Reference: audio.ID, MIMEType: audio.MIMEType}}
		}
	}

	for _, withCaption := range []*mediaWithCaption{m.Image, m.Video, m.Document} {
		if withCaption != nil && withCaption.Caption != "" {
			return messaging.Content{Type: messaging.ContentTypeText, Text: withCaption.Caption}
		}
	}

	return messaging.Content{
		Type:        messaging.ContentTypeUnsupported,
		Description: describeWhatsAppAttachment(m),
	}
}

func describeWhatsAppAttachment(m inboundMessage) string {
	switch {
	case m.Image != nil:
		return "photo"
	case m.Voice != nil:
		return "voice message"
	case m.Audio != nil:
		return "audio file"
	case m.Video != nil:
		return "video"
	case m.Sticker != nil:
		return "sticker"
	case m.Document != nil:
		return "file"
	case m.Location != nil:
		return "location"
	case len(m.Contacts) > 0:
		return "contact"
	default:
		return "message"
	}
}

// SendWhatsApp delivers a text message through the Cloud API.
func (c *Client) SendWhatsApp(ctx context.Context, msg messaging.Outgoing) error {
	if msg.Provider != messaging.ProviderWhatsApp {
		return fmt.Errorf("whatsapp client cannot deliver to %s", msg.Provider)
	}
	if err := msg.Validate(); err != nil {
		return err
	}
	if c.phoneNumberID == "" {
		return fmt.Errorf("whatsapp: no phone number id is configured")
	}
	// Plain HTTPS links remain tappable beside list/reply controls. Do not drop
	// them when this channel uses its native interactive choice list.
	for _, link := range msg.Links {
		msg.Text += "\n\n" + link.Label + ": " + link.URL
	}
	msg.Links = nil

	if payload, preceding := whatsAppInteractive(msg); payload != nil {
		for i, chunk := range preceding {
			if err := c.SendWhatsApp(ctx, messaging.Outgoing{Provider: msg.Provider, ExternalThreadID: msg.ExternalThreadID, Text: chunk}); err != nil {
				if i > 0 {
					return fmt.Errorf("%w: partial reply: %w", messaging.ErrDeliveryUncertain, err)
				}
				return err
			}
		}
		err := c.post(ctx, c.phoneNumberID+"/messages", payload)
		if err != nil && len(preceding) > 0 {
			return fmt.Errorf("%w: partial reply: %w", messaging.ErrDeliveryUncertain, err)
		}
		return err
	}
	// When no choice fits a native row, clients can still reply with its name.
	for _, choice := range msg.Choices {
		if !strings.Contains(msg.Text, choice.Label) {
			msg.Text += "\n• " + choice.Label
		}
	}
	if chunks := textChunks(msg.Text, 4096); len(chunks) > 1 {
		for i, chunk := range chunks {
			if err := c.SendWhatsApp(ctx, messaging.Outgoing{Provider: msg.Provider, ExternalThreadID: msg.ExternalThreadID, Text: chunk}); err != nil {
				if i > 0 {
					return fmt.Errorf("%w: partial reply: %w", messaging.ErrDeliveryUncertain, err)
				}
				return err
			}
		}
		return nil
	}

	payload := sendTextRequest{
		MessagingProduct: "whatsapp",
		RecipientType:    "individual",
		To:               msg.ExternalThreadID,
		Type:             "text",
	}
	// Link previews are off: a preview card of whatever a service name happens
	// to resemble is noise in a booking conversation.
	payload.Text.PreviewURL = false
	payload.Text.Body = msg.Text

	return c.post(ctx, c.phoneNumberID+"/messages", payload)
}

// Send makes the client satisfy the application's Sender port for WhatsApp.
func (c *Client) Send(ctx context.Context, msg messaging.Outgoing) error {
	return c.SendWhatsApp(ctx, msg)
}

// BeginFeedback marks the inbound WhatsApp message read and shows the native
// typing indicator in the same Cloud API operation.
func (c *Client) BeginFeedback(ctx context.Context, msg messaging.Envelope) error {
	if c.phoneNumberID == "" || msg.ExternalMessageID == "" {
		return nil
	}
	return c.post(ctx, c.phoneNumberID+"/messages", map[string]any{
		"messaging_product": "whatsapp",
		"status":            "read",
		"message_id":        msg.ExternalMessageID,
		"typing_indicator":  map[string]string{"type": "text"},
	})
}

// WhatsApp ends the typing state when the reply is sent (or after its own
// timeout), so there is no separate stop operation.
func (c *Client) EndFeedback(context.Context, messaging.Envelope) error { return nil }
