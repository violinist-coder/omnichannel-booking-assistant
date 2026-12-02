package appointmentmessage

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestBookingSMSWelcomesGuestWithVisitDetailsAndParking(t *testing.T) {
	r := New(Business{
		Address: LocalizedText{English: "Myasnikyan 1/6, Yerevan", Armenian: "Մյասնիկյան 1/6, Երևան", Russian: "Мясникян 1/6, Ереван"},
		Phone:   "+37494768067",
	}, time.FixedZone("Yerevan", 4*60*60))
	cases := []struct {
		lang                  Language
		name, specialist      string
		status, closing, gate string
	}{
		{English, "Anna Smith", "Lusine", "Anna, you're booked!", "See you at E-Motion!", "Call ahead so we can open the gate."},
		{Russian, "Анна Петрова", "Лусине", "Анна, вы записаны!", "Ждём вас в E-Motion!", "Позвоните заранее — откроем шлагбаум."},
		{Armenian, "Աննա Մանուկյան", "Լուսինե", "Աննա, Ձեր այցը հաստատված է։", "Սիրով սպասում ենք E-Motion-ում։", "Նախապես զանգեք՝ բացենք ուղեփակոցը։"},
	}
	for _, test := range cases {
		a := Appointment{
			StartsAt: time.Date(2026, 10, 6, 6, 30, 0, 0, time.UTC), CustomerName: test.name,
			Service: "Full body massage", Specialist: test.specialist, Reference: "123456789",
			CalendarURL: "https://book.motionconcept.rest/calendar/123456789?key=private",
		}
		text := r.ConfirmationSMS("Booking confirmed", a, test.lang)
		for _, want := range []string{test.status, "06.10.2026 10:30", test.specialist, r.business.Address.In(test.lang), test.gate, r.business.Phone, test.closing} {
			if !strings.Contains(text, want) {
				t.Errorf("%s confirmation missing %q: %q", test.lang, want, text)
			}
		}
		if strings.Contains(text, "private") || strings.Contains(text, "://") || strings.Contains(text, a.Reference) || strings.Contains(text, a.Service) || smsUnits(text) > 201 {
			t.Errorf("%s confirmation should be short, plain and personal: %q", test.lang, text)
		}
		if test.lang == Russian {
			const want = `Анна, вы записаны!
06.10.2026 10:30, мастер Лусине
Мясникян 1/6, Ереван
Есть парковка. Позвоните заранее — откроем шлагбаум. +37494768067
Ждём вас в E-Motion!`
			if text != want {
				t.Errorf("Russian booking SMS: got %q, want %q", text, want)
			}
		}
	}
}

func TestBookingSMSIncludesCallForGateWhenSpaceAllows(t *testing.T) {
	r := New(Business{Phone: "+37494768067"}, time.UTC)
	a := Appointment{StartsAt: time.Date(2026, 10, 6, 6, 30, 0, 0, time.UTC)}
	for lang, call := range map[Language]string{English: "Call ahead so we can open the gate", Armenian: "Նախապես զանգեք՝ բացենք ուղեփակոցը", Russian: "Позвоните заранее — откроем шлагбаум"} {
		got := r.ConfirmationSMS("", a, lang)
		if !strings.Contains(got, call) || !strings.Contains(got, r.business.Phone) || strings.Contains(got, ", !") {
			t.Errorf("%s confirmation without a customer name: %q", lang, got)
		}
	}
}

func TestBookingSMSKeepsUnusuallyLongVisitDetailsWithinSegmentLimit(t *testing.T) {
	address := strings.Repeat("Մյասնիկյան 🙂 ", 30)
	r := New(Business{Address: LocalizedText{English: address, Armenian: address, Russian: address}, Phone: "+37494768067"}, time.UTC)
	a := Appointment{CustomerName: strings.Repeat("Աննա🙂", 30), Specialist: strings.Repeat("Լուսինե🙂", 30), StartsAt: time.Date(2026, 10, 6, 6, 30, 0, 0, time.UTC)}
	for lang, parking := range map[Language]string{English: "Parking", Armenian: "Կայանատեղի", Russian: "парковка"} {
		text := r.ConfirmationSMS("", a, lang)
		for _, want := range []string{"Աննա", "Լուսինե", "Մյասնիկյան", "06.10.2026 06:30", parking} {
			if !strings.Contains(text, want) {
				t.Errorf("%s confirmation missing %q: %q", lang, want, text)
			}
		}
		if len(utf16.Encode([]rune(text))) > 201 {
			t.Errorf("%s confirmation exceeds three segments: %q", lang, text)
		}
	}
}

func TestBookingNoticesOmitLinksEvenWhenPastedIntoFields(t *testing.T) {
	r := New(Business{Address: LocalizedText{English: "Myasnikyan 1/6 www.example.am/maps"}, Phone: "+37494768067"}, time.UTC)
	a := Appointment{
		StartsAt: time.Date(2026, 10, 6, 6, 30, 0, 0, time.UTC), CustomerName: "https://example.am Anna",
		Service: "Massage example.am/treatment", Specialist: "Lusine t.me/account", Reference: "secret-reference",
		CalendarURL: "https://book.motionconcept.rest/calendar?key=private",
	}
	for _, title := range []string{"Booking updated", "Booking cancelled", "Appointment reminder"} {
		text := r.SMS(title+" www.example.am", a, English)
		if !strings.Contains(text, title) || !strings.Contains(text, "06.10.2026 06:30") || !strings.Contains(text, "Massage · Lusine") || strings.Contains(text, "Parking") {
			t.Errorf("booking status or visit details changed: %q", text)
		}
		for _, got := range []string{text, r.ConfirmationSMS(title, a, English)} {
			for _, link := range []string{"www.", "://", "example.am", "t.me", "private", a.Reference} {
				if strings.Contains(got, link) {
					t.Errorf("plain booking SMS contains %q: %q", link, got)
				}
			}
		}
	}
}

func TestSMSPreservesLocalTimeAndCallbackWithinThreeUnicodeSegments(t *testing.T) {
	r := New(Business{Address: LocalizedText{English: strings.Repeat("Address ", 30), Armenian: strings.Repeat("Հասցե ", 30), Russian: strings.Repeat("Адрес ", 30)}, Phone: "+37494768067"}, time.FixedZone("Yerevan", 4*60*60))
	a := Appointment{StartsAt: time.Date(2026, 10, 6, 6, 30, 0, 0, time.UTC), Service: strings.Repeat("Massage 🙂 ", 30), Specialist: strings.Repeat("Մասնագետ ", 20)}
	for _, lang := range []Language{English, Armenian, Russian} {
		text := r.SMS(strings.Repeat("Հաստատում ", 20), a, lang)
		if len(utf16.Encode([]rune(text))) > 201 || !strings.Contains(text, "06.10.2026 10:30") || !strings.HasSuffix(text, "+37494768067") {
			t.Fatalf("SMS lost facts or exceeds budget: %q", text)
		}
	}
}

func TestSMSWithoutTreatmentKeepsSpecialistWithoutDanglingSeparator(t *testing.T) {
	r := New(Business{Phone: "+37494768067"}, time.UTC)
	a := Appointment{StartsAt: time.Date(2026, 10, 11, 11, 0, 0, 0, time.UTC), Specialist: "Test specialist"}
	for _, lang := range []Language{English, Armenian, Russian} {
		text := r.SMS("Appointment update", a, lang)
		if !strings.Contains(text, "\nTest specialist\n") || strings.Contains(text, " · ") || !strings.Contains(text, "11.10.2026 11:00") {
			t.Fatalf("SMS without treatment lost its visit details: %q", text)
		}
	}
}

func TestSMSPreservesStreetAbbreviationsWhenRemovingLinks(t *testing.T) {
	const address = "г.Ереван, ул.Мясникяна 1/6"
	got := smsField(address+" карта.рф/map motionconcept.rest", 80)
	if got != address {
		t.Errorf("expected plain address %q, got %q", address, got)
	}
}
