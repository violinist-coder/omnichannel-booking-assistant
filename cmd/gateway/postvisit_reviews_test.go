package main

import (
	"strings"
	"testing"
)

func TestReviewLinksOpenTheOwnedComposerWithoutPresetRating(t *testing.T) {
	for _, lang := range []string{"en", "ru", "hy"} {
		text, links := reviewCopy(lang)
		if text == "" || len(links) != 2 || links[0].URL != "https://book.motionconcept.rest/reviews/?write=1&lang="+lang || !strings.Contains(links[1].URL, "159889041599") {
			t.Fatalf("invalid feedback copy: %s %v", lang, links)
		}
		if strings.Contains(links[0].URL, "rating=") {
			t.Fatal("review rating must be the customer's choice")
		}
	}
}
