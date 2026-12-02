package meta

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/messaging"
)

// The complete label travels in the payload, never in a truncated UI title.
// The conversation validates the nonce against the last delivered prompt.
func choicePayload(token, label string) string {
	return "c:" + token + ":" + base64.RawURLEncoding.EncodeToString([]byte(label))
}

func decodeChoice(payload string) (token, label string) {
	parts := strings.SplitN(payload, ":", 3)
	if len(parts) != 3 || parts[0] != "c" || parts[1] == "" || len(payload) > 1000 {
		return "invalid", "Expired choice"
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !utf8.Valid(decoded) || len(decoded) == 0 {
		return "invalid", "Expired choice"
	}
	return parts[1], string(decoded)
}

func shortened(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	return string(r[:limit-1]) + "…"
}

func choiceTitle(label string, limit int) string {
	return shortened(strings.TrimSpace(label), limit)
}

type quickReply struct {
	ContentType string `json:"content_type"`
	Title       string `json:"title"`
	Payload     string `json:"payload"`
}

func quickReplies(msg messaging.Outgoing) []quickReply {
	var result []quickReply
	for i, choice := range msg.Choices {
		if i == 13 {
			break
		}
		payload := choicePayload(msg.ChoiceToken, choice.Label)
		if len(payload) > 1000 {
			continue
		}
		result = append(result, quickReply{"text", choiceTitle(choice.Label, 20), payload})
	}
	return result
}

func whatsAppMenu(language string) (button, instruction string) {
	if i := strings.IndexAny(language, "-_"); i >= 0 {
		language = language[:i]
	}
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "ru":
		return "Меню", "Пожалуйста, нажмите кнопку «Меню» под этим сообщением и выберите нужный пункт."
	case "hy":
		return "Մենյու", "Խնդրում ենք սեղմել այս հաղորդագրության տակ գտնվող «Մենյու» կոճակը և ընտրել ցանկալի տարբերակը։"
	default:
		return "Menu", "Please tap the Menu button below this message and choose an option."
	}
}

// The final interactive message carries both the instruction and its button.
func whatsAppInteractive(msg messaging.Outgoing) (payload any, preceding []string) {
	type row struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description,omitempty"`
	}
	rows := make([]row, 0, len(msg.Choices))
	for i, choice := range msg.Choices {
		if i == 10 {
			break
		}
		payload := choicePayload(msg.ChoiceToken, choice.Label)
		// Row IDs are limited to 200 characters. Large labels remain in the
		// numbered text fallback instead of causing the whole API request to fail.
		if len(payload) > 200 {
			continue
		}
		rows = append(rows, row{payload, choiceTitle(choice.Label, 24), ""})
	}
	if len(rows) == 0 {
		return nil, nil
	}
	interactive := map[string]any{}
	// Three or fewer short choices can be answered directly in the chat.
	if len(rows) <= 3 {
		var buttons []any
		for _, r := range rows {
			buttons = append(buttons, map[string]any{"type": "reply", "reply": map[string]string{"id": r.ID, "title": shortened(r.Title, 20)}})
		}
		interactive["type"] = "button"
		interactive["action"] = map[string]any{"buttons": buttons}
	} else {
		button, instruction := whatsAppMenu(msg.Language)
		interactive["type"] = "list"
		interactive["action"] = map[string]any{"button": button, "sections": []any{map[string]any{"rows": rows}}}
		msg.Text += "\n\n" + instruction
	}
	chunks := textChunks(msg.Text, 1024)
	interactive["body"] = map[string]string{"text": chunks[len(chunks)-1]}
	return map[string]any{"messaging_product": "whatsapp", "recipient_type": "individual", "to": msg.ExternalThreadID, "type": "interactive", "interactive": interactive}, chunks[:len(chunks)-1]
}

// Split on a line boundary when possible. Never split UTF-8 bytes or drop
// practical visit details to fit a provider's text limit.
func textChunks(text string, limit int) []string {
	var chunks []string
	for utf8.RuneCountInString(text) > limit {
		runes := []rune(text)
		end := limit
		for i := limit - 1; i > limit/2; i-- {
			if runes[i] == '\n' {
				end = i
				break
			}
		}
		chunks = append(chunks, string(runes[:end]))
		text = strings.TrimLeft(string(runes[end:]), "\n")
	}
	if text != "" {
		chunks = append(chunks, text)
	}
	return chunks
}
