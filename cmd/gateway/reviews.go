package main

import (
	"context"
	"errors"

	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/messaging/meta"
	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/messaging/telegram"
	"github.com/aramyants/omnichannel-booking-assistant/internal/application/notifications"
	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/messaging"
)

func reviewCopy(lang string) (string, []messaging.Link) {
	text := map[string]string{
		"hy": "Շնորհակալություն E-motion այցելելու համար։ Եթե հարմար է, խնդրում ենք կիսվել Ձեր կարծիքով մեր առցանց ձևում կամ Yandex-ում։ Ձեր կարծիքը կօգնի բարելավել սպասարկումը։",
		"ru": "Спасибо за визит в E-motion. Если Вам удобно, поделитесь впечатлениями в нашей онлайн-форме или на Яндексе. Ваш отзыв поможет улучшить обслуживание.",
		"en": "Thank you for visiting E-motion. If convenient, please share your experience through our online form or on Yandex. Your feedback helps us improve our service.",
	}[lang]
	labels := map[string][]string{"hy": {"Թողնել կարծիք", "Կարծիք Yandex-ում"}, "ru": {"Оставить отзыв", "Отзыв на Яндексе"}, "en": {"Leave feedback", "Review on Yandex"}}[lang]
	return text, []messaging.Link{{Label: labels[0], URL: "https://book.motionconcept.rest/reviews/?write=1&lang=" + lang}, {Label: labels[1], URL: "https://yandex.com/maps/org/159889041599/reviews/"}}
}

func (s nativeNotificationSender) sendReviewRequest(ctx context.Context, target notifications.Target, notice notifications.Notice, lang string) (bool, error) {
	text, links := reviewCopy(lang)
	if target.Channel == notifications.WhatsApp {
		if s.wa == nil {
			return true, errors.New("WhatsApp unavailable")
		}
		// Only the purpose-specific, approved utility template is selected by
		// notification policy. Never send proactive free-form WhatsApp messages.
		when := notice.Snapshot.Booking.StartsAt.In(s.location).Format("02.01.2006 · 15:04")
		err := s.wa.SendBookingTemplateWithReference(ctx, target.Address, target.TemplateID, lang, []string{when}, "native-booking:"+notice.ID)
		return errors.Is(err, meta.ErrRejected), err
	}
	if target.Channel != notifications.Telegram {
		return true, errors.New("feedback requests do not use SMS")
	}
	if target.StudioAccount {
		if s.account == nil {
			return true, errors.New("studio Telegram account unavailable")
		}
		for _, link := range links {
			text += "\n" + link.Label + ": " + link.URL
		}
		return s.account.Send(ctx, target.Address, text, notice.ID)
	}
	msg := messaging.Outgoing{Provider: messaging.ProviderTelegram, ExternalThreadID: target.Address, Text: text}
	msg = msg.WithLinks(links)
	err := s.tg.Send(ctx, msg)
	if err == nil && s.store != nil {
		if historyErr := s.recordTranscript(ctx, msg, notice, lang); historyErr != nil && s.logger != nil {
			s.logger.ErrorContext(ctx, "accepted feedback request transcript could not be saved")
		}
	}
	var rejected *telegram.APIError
	return errors.As(err, &rejected) && rejected.StatusCode >= 400 && rejected.StatusCode < 500 && rejected.Code != 429, err
}
