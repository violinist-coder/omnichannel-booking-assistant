package assistant

import (
	"regexp"
	"strings"

	"github.com/aramyants/omnichannel-booking-assistant/internal/application/appointmentmessage"
	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/booking"
)

var sexualServiceRequest = regexp.MustCompile(`(?i)(happy[\s_-]*end(?:ing)?|эротич|эротик|интимн|секс[ -]*услуг|sexual service|erotic|nuru massage|հեփի[ -]*էնդ|հափի[ -]*էնդ|ինտիմ|էրոտիկ)`)

const studioFacts = `Owner-confirmed studio facts:
- Published opening hours are 10:00–22:00, Asia/Yerevan. Opening hours do not prove an appointment is available; check live availability.
- Parking is available. Ask guests to call the studio before they arrive so staff can open the parking gate for them. Do not invent a parking fee, reservation, valet service or guaranteed free space.
- There is no jacuzzi. Explicitly say this when asked; do not offer one or invent a package. Other facilities must be checked against confirmed business information.
- Couples massage is available for two guests. This is different from Four Hands, which is two specialists treating one guest. Never claim that two simultaneous appointments are booked until both have actually been confirmed. If paired availability cannot be verified with the available tools, explain this and offer staff coordination.
- This studio provides professional, non-sexual massage only. Never suggest, negotiate, book or hand off a request for erotic services or a happy ending. Decline that service briefly and respectfully, without flirting or shaming the person. A normal request about treatment coverage is not evidence of sexual intent.
- In English customer-facing bot replies use Relaxation massage instead of Motion Relax or Full body. This is a display name only: retain the native service IDs, durations and prices when using tools. Do not invent a new service.
`

func publicBotWording(text string, lang language) string {
	return appointmentmessage.BotWording(text, appointmentmessage.Language(lang))
}

// Display aliases resolve only against the live catalogue and selected category.
// The native IDs and names used for booking never change.
func canonicalCatalogueInput(services []booking.Service, category, input string, lang language) string {
	if lang != languageEnglish {
		return input
	}
	matches := map[string]bool{}
	for _, service := range services {
		if strings.EqualFold(publicBotWording(service.Category, lang), input) {
			matches[service.Category] = true
		}
		if service.Category == category && strings.EqualFold(publicBotWording(service.Name, lang), input) {
			matches[service.Name] = true
		}
	}
	if len(matches) == 1 {
		for native := range matches {
			return native
		}
	}
	return input
}

func studioPolicyReply(sess *session, text string) (string, bool) {
	if sexualServiceRequest.MatchString(text) {
		sess.conv.Draft, sess.conv.BookingChange = nil, nil
		sess.offer()
		return map[language]string{
			languageEnglish:  "We offer professional, non-sexual massage only. Erotic services and happy endings are not available.",
			languageRussian:  "В студии проводится только профессиональный массаж. Интимные услуги и «happy end» не предоставляются.",
			languageArmenian: "Ստուդիայում առաջարկվում է միայն մասնագիտական մերսում։ Ինտիմ ծառայություններ և «happy end» չեն մատուցվում։",
		}[supportedStudioLanguage(sess.language)], true
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, "jacuzzi") || strings.Contains(lower, "hot tub") || strings.Contains(lower, "джакуз") || strings.Contains(lower, "ջակուզ") {
		sess.offer()
		return map[language]string{
			languageEnglish:  "The studio does not have a jacuzzi. We offer professional massage treatments.",
			languageRussian:  "В студии нет джакузи. Мы предлагаем профессиональные массажные процедуры.",
			languageArmenian: "Ստուդիայում ջակուզի չունենք։ Առաջարկում ենք մասնագիտական մերսման ծառայություններ։",
		}[supportedStudioLanguage(sess.language)], true
	}
	return "", false
}

func supportedStudioLanguage(lang language) language {
	if lang == languageRussian || lang == languageArmenian {
		return lang
	}
	return languageEnglish
}
