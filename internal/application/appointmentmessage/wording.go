package appointmentmessage

import "regexp"

var relaxationTerms = regexp.MustCompile(`(?i)\b(?:motion[\s-]+relax|full[\s-]*body(?:[\s-]+massage)?)\b`)

// BotWording changes presentation only, never a service ID or catalogue entry.
func BotWording(text string, lang Language) string {
	if lang == English {
		return relaxationTerms.ReplaceAllString(text, "Relaxation massage")
	}
	return text
}
