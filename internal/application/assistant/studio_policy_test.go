package assistant

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/booking"
	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/conversation"
)

func TestExplicitSexualRequestsAreDeclinedWithoutAIBookingOrHandoff(t *testing.T) {
	for _, input := range []string{"Happy end?", "HAPPY-ending please", "эротический массаж", "ինտիմ ծառայություն կա՞"} {
		sess := &session{language: languageEnglish, conv: &conversation.Conversation{Draft: &booking.Draft{}}}
		text, handled := studioPolicyReply(sess, input)
		if !handled || !strings.Contains(text, "not available") || sess.conv.Draft != nil || sess.handoffReason != "" {
			t.Fatalf("request %q: %q, handled=%v", input, text, handled)
		}
	}
	if _, handled := studioPolicyReply(&session{}, "What does full body massage include?"); handled {
		t.Fatal("normal coverage question was treated as a sexual request")
	}
}

func TestJacuzziIsUnavailableInEverySupportedLanguage(t *testing.T) {
	for lang, input := range map[language]string{languageEnglish: "Is there a jacuzzi?", languageRussian: "Есть джакузи?", languageArmenian: "Ջակուզի ունե՞ք"} {
		text, handled := studioPolicyReply(&session{language: lang}, input)
		if !handled || text == "" {
			t.Fatalf("missing factual answer for %s", lang)
		}
	}
}

func TestBotEnglishAliasesKeepNativeCatalogueAndServiceChoice(t *testing.T) {
	services := []booking.Service{{ID: "native-80", Category: "Motion Relax", Name: "Motion Relax · 80 min", Duration: 80 * time.Minute, PriceMin: 27000}}
	if got := publicBotWording("Motion Relax · 80 min\nFull-body massage — 27,000 AMD", languageEnglish); got != "Relaxation massage · 80 min\nRelaxation massage — 27,000 AMD" {
		t.Fatal(got)
	}
	if got := canonicalCatalogueInput(services, "", "Relaxation massage", languageEnglish); got != "Motion Relax" {
		t.Fatal(got)
	}
	if got := canonicalCatalogueInput(services, "Motion Relax", "Relaxation massage · 80 min", languageEnglish); got != services[0].Name {
		t.Fatal(got)
	}
	if services[0].ID != "native-80" || services[0].Name != "Motion Relax · 80 min" || services[0].PriceMin != 27000 {
		t.Fatal("native catalogue changed")
	}
	if got := publicBotWording("Motion Relax", languageRussian); got != "Motion Relax" {
		t.Fatal("non-English wording changed")
	}
}

func TestEnglishAliasButtonsNavigateToTheNativeService(t *testing.T) {
	calendar := defaultScheduling()
	calendar.services = []booking.Service{{ID: "native-80", Category: "Motion Relax", Name: "Full body · 80 min", Duration: 80 * time.Minute, PriceMin: 27000}}
	sender := &fakeSender{}
	svc, store := newAIService(t, nil, calendar, sender)
	for i, text := range []string{"/services", "Relaxation massage", "Relaxation massage · 80 min"} {
		msg := incomingText(fmt.Sprint("alias-", i), text)
		msg.Sender.Language = "en"
		if err := svc.Handle(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
		reply := sender.sent[len(sender.sent)-1]
		if strings.Contains(reply.Text, "Motion Relax") || strings.Contains(strings.ToLower(reply.Text), "full body") {
			t.Fatal("native name leaked into English bot reply")
		}
	}
	conv := openConversation(t, store)
	if conv.CatalogueServiceID != "native-80" || conv.CatalogueCategory != "Motion Relax" || conv.CataloguePhase != "detail" {
		t.Fatalf("display alias lost the native selection: %+v", conv)
	}
}
