package appointmentmessage

import (
	"regexp"
	"strings"
	"unicode/utf16"
)

const maxSMS = 201 // three concatenated Unicode SMS segments

// A catalog or contact field can itself contain a link. The SMS fallback
// carries plain appointment details, never calendar tokens or pasted URLs.
var smsLink = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.|mailto:|tel:)\S+|(?:[\w.+-]+@)?(?:[\pL\pN-]+\.)+(?:[a-z]{2,63}|xn--[a-z0-9-]+|рф|հայ)(?::[0-9]+)?(?:[/?#]\S*)?|(?:[0-9]{1,3}\.){3}[0-9]{1,3}(?::[0-9]+)?(?:[/?#]\S*)?`)

// SMS renders changes, cancellations and reminders with their original status.
func (r Renderer) SMS(title string, a Appointment, lang Language) string {
	lines := []string{"E-Motion Concept", smsField(title, 42), a.StartsAt.In(r.location).Format("02.01.2006 15:04")}
	service, specialist := smsField(a.Service, 45), smsField(a.Specialist, 20)
	if service != "" && specialist != "" {
		service += " · " + specialist
	} else {
		service += specialist
	}
	for _, field := range []string{service, smsField(r.business.Address.In(lang), 34), smsPhone(r.business.Phone)} {
		if field != "" {
			lines = append(lines, field)
		}
	}
	return strings.Join(lines, "\n")
}

type confirmationSMSCopy struct {
	status, namedStatus, specialist string
	parking, gate, closing          string
}

var confirmationSMSText = map[Language]confirmationSMSCopy{
	English: {
		status: "Your booking is confirmed!", namedStatus: "%s, you're booked!", specialist: " with ",
		parking: "Parking available.", gate: "Parking available. Call ahead so we can open the gate.", closing: "See you at E-Motion!",
	},
	Armenian: {
		status: "Ձեր այցը հաստատված է։", namedStatus: "%s, Ձեր այցը հաստատված է։", specialist: ", մասնագետ՝ ",
		parking: "Կայանատեղի կա։", gate: "Կայանատեղի կա։ Նախապես զանգեք՝ բացենք ուղեփակոցը։", closing: "Սիրով սպասում ենք E-Motion-ում։",
	},
	Russian: {
		status: "Вы записаны!", namedStatus: "%s, вы записаны!", specialist: ", мастер ",
		parking: "Есть парковка.", gate: "Есть парковка. Позвоните заранее — откроем шлагбаум.", closing: "Ждём вас в E-Motion!",
	},
}

// ConfirmationSMS includes the guest's visit details and a short parking note.
// Reserve the complete status, date, parking and closing even for unusually long names.
func (r Renderer) ConfirmationSMS(_ string, a Appointment, lang Language) string {
	copy, ok := confirmationSMSText[lang]
	if !ok {
		copy = confirmationSMSText[English]
	}
	status := copy.status
	firstName, _, _ := strings.Cut(smsField(a.CustomerName, 60), " ")
	if firstName != "" {
		status = replaceName(copy.namedStatus, smsField(firstName, 26))
	}
	when := a.StartsAt.In(r.location).Format("02.01.2006 15:04")
	if specialist := smsField(a.Specialist, 40); specialist != "" {
		when += copy.specialist + specialist
	}
	facts := status + "\n" + when
	addressBudget := maxSMS - smsUnits(facts+"\n\n"+copy.parking+"\n"+copy.closing)
	if address := smsField(r.business.Address.In(lang), addressBudget); address != "" {
		facts += "\n" + address
	}
	phone := smsPhone(r.business.Phone)
	for _, note := range []string{copy.gate, copy.parking} {
		line := strings.TrimSpace(note + " " + phone)
		text := facts + "\n" + line + "\n" + copy.closing
		if smsUnits(text) <= maxSMS {
			return text
		}
	}
	return facts + "\n" + copy.parking + "\n" + copy.closing
}

// A callback is sent intact or omitted. Never send a truncated phone number.
func smsPhone(raw string) string {
	phone := inline(smsLink.ReplaceAllString(raw, " "))
	if smsUnits(phone) > 20 {
		phone = strings.NewReplacer(" ", "", "(", "", ")", "", "-", "", ".", "").Replace(phone)
	}
	if smsUnits(phone) > 20 {
		return ""
	}
	return phone
}

func smsUnits(text string) int { return len(utf16.Encode([]rune(text))) }

func smsField(text string, limit int) string {
	text = inline(smsLink.ReplaceAllString(text, " "))
	if smsUnits(text) <= limit {
		return text
	}
	if limit < 2 {
		return ""
	}
	var truncated []rune
	units := 0
	for _, char := range text {
		size := 1
		if char > 0xffff {
			size = 2
		}
		if units+size > limit-1 {
			break
		}
		truncated = append(truncated, char)
		units += size
	}
	return strings.TrimSpace(string(truncated)) + "…"
}
