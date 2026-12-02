package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/messaging/meta"
	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/messaging/smsgate"
	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/messaging/telegram"
	"github.com/aramyants/omnichannel-booking-assistant/internal/adapters/persistence/memory"
	"github.com/aramyants/omnichannel-booking-assistant/internal/application/appointmentmessage"
	"github.com/aramyants/omnichannel-booking-assistant/internal/application/notifications"
	"github.com/aramyants/omnichannel-booking-assistant/internal/domain/booking"
)

func TestNativeBookingConfirmationSendsPlainTextSMS(t *testing.T) {
	const phone = "+12025550123"
	const eventID = "test-booking-created"
	messageID := nativeSMSMessageID(eventID, phone)
	texts := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/3rdparty/v1/messages" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected SMSGate request: %s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		var payload struct {
			ID                 string
			TextMessage        struct{ Text string }
			PhoneNumbers       []string
			DeviceID           string
			SIMNumber          int
			ValidUntil         time.Time
			Priority           int
			WithDeliveryReport bool
		}
		// Only the SMSGate text envelope is valid here, including inside
		// textMessage. Reject MMS, binary data, attachments and other fields.
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if payload.ID != messageID || !slices.Equal(payload.PhoneNumbers, []string{phone}) ||
			payload.DeviceID != "test-device" || payload.SIMNumber != 1 || !payload.WithDeliveryReport {
			t.Error("SMS did not target the configured device, SIM and single customer")
		}
		texts <- payload.TextMessage.Text
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(smsgate.Status{ID: messageID, State: smsgate.Pending})
	}))
	defer server.Close()
	client, err := smsgate.NewClient(smsgate.Config{APIBaseURL: server.URL + "/3rdparty/v1", Username: "local", Password: "local", DeviceID: "test-device", SIMNumber: 1}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	store := memory.New()
	key := notifications.Key("record", "123456789")
	if err := store.TransactNotifications(t.Context(), []string{key}, func(rows map[string]*notifications.Entry) error {
		*rows[key] = notifications.Entry{Kind: "record", CalendarID: "4f9dede7-2d99-4e35-ac51-9783499854cb", CalendarPhone: phone}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	location := time.FixedZone("Yerevan", 4*60*60)
	const address = "Мясникяна 1/6"
	sender := nativeNotificationSender{store: store, sms: client, location: location, bookingURL: "https://book.motionconcept.rest",
		renderer: appointmentmessage.New(appointmentmessage.Business{Address: appointmentmessage.LocalizedText{Russian: address}, Phone: "+37494768067"}, location)}
	start := time.Now().Add(24 * time.Hour)
	notice := notifications.Notice{ID: eventID, Purpose: notifications.BookingCreated, Snapshot: notifications.Snapshot{Phone: phone, Booking: booking.Booking{
		ExternalID: "123456789", CustomerName: "Анна Иванова", StaffName: "Мира", ServiceNames: []string{"Массаж"},
		Status: booking.StatusConfirmed, StartsAt: start, Duration: time.Hour,
	}}}
	if _, err := sender.SendNotification(t.Context(), notifications.Target{Channel: notifications.SMS, Address: phone}, notice, "ru"); err != nil {
		t.Fatal(err)
	}
	select {
	case sms := <-texts:
		for _, want := range []string{"Анна", "Мира", address, start.In(location).Format("15:04"), "парк"} {
			if !strings.Contains(strings.ToLower(sms), strings.ToLower(want)) {
				t.Errorf("confirmation SMS missing %q: %q", want, sms)
			}
		}
		for _, link := range []string{"://", "www.", "t.me/", "/calendar/", "book.motionconcept.rest"} {
			if strings.Contains(strings.ToLower(sms), link) {
				t.Errorf("link in plain confirmation SMS: %q", sms)
			}
		}
	default:
		t.Fatal("no outbound SMS received at the local gateway")
	}
}

func TestWhatsAppBookingTemplateParking(t *testing.T) {
	type parameter struct{ Type, Text string }
	type component struct {
		Type       string
		Parameters []parameter
	}
	requests := make(chan []component, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Template struct{ Components []component }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- payload.Template.Components
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	wa, err := meta.NewClient("test-token", "test-phone", meta.WithBaseURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	sender := nativeNotificationSender{wa: wa, location: time.FixedZone("Yerevan", 4*60*60)}
	target := notifications.Target{Channel: notifications.WhatsApp, Address: "15550000000", TemplateID: "booking_update"}
	snapshot := notifications.Snapshot{Booking: booking.Booking{
		StartsAt: time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC), ServiceNames: []string{"Massage"}, StaffName: "Ani",
	}}
	for _, tc := range []struct {
		lang    string
		purpose notifications.Purpose
		status  string
	}{
		{"ru", notifications.BookingCreated, "Ваша запись подтверждена. У нас есть парковка. Пожалуйста, позвоните нам перед приездом — мы откроем для вас шлагбаум."},
		{"en", notifications.BookingCreated, "Your booking is confirmed. Parking is available at the studio. Please call us before you arrive so we can open the gate for you."},
		{"hy", notifications.BookingCreated, "Ձեր ամրագրումը հաստատված է։ Ստուդիան ունի կայանատեղի։ Խնդրում ենք նախքան ժամանելը զանգահարել մեզ, որպեսզի բացենք ուղեփակոցը։"},
		{"ru", notifications.BookingChanged, "Ваша запись изменена"},
		{"en", notifications.BookingCancelled, "Your booking has been cancelled"},
	} {
		t.Run(string(tc.purpose)+"/"+tc.lang, func(t *testing.T) {
			notice := notifications.Notice{ID: "event", Snapshot: snapshot, Purpose: tc.purpose}
			if _, err := sender.SendNotification(t.Context(), target, notice, tc.lang); err != nil {
				t.Fatal(err)
			}
			select {
			case components := <-requests:
				if len(components) != 1 || components[0].Type != "body" || len(components[0].Parameters) != 3 {
					t.Fatalf("unexpected template components: %+v", components)
				}
				for i, want := range []string{tc.status, "19.11.2026 · 14:00", "Massage · Ani"} {
					if p := components[0].Parameters[i]; p.Type != "text" || p.Text != want {
						t.Errorf("parameter %d = %+v, want text %q", i+1, p, want)
					}
				}
			default:
				t.Fatal("WhatsApp template was not sent")
			}
		})
	}
}

func TestTelegramStaffAlertRetriesOnlyDefiniteRejections(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		rejected bool
	}{
		{"accepted", nil, false},
		{"rate limited", &telegram.APIError{StatusCode: 429, Code: 429}, true},
		{"blocked", &telegram.APIError{StatusCode: 403, Code: 403}, true},
		{"unreadable error", &telegram.APIError{StatusCode: 400}, false},
		{"server error", &telegram.APIError{StatusCode: 503, Code: 503}, false},
		{"transport unknown", context.DeadlineExceeded, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := telegramAlertRejected(test.err); got != test.rejected {
				t.Fatalf("definite rejection=%v, want %v", got, test.rejected)
			}
		})
	}
}

type ingestSpy struct {
	calls int
	event notifications.Event
}

type taskAuth struct{ err error }

func (a taskAuth) Authorize(context.Context, string) error { return a.err }

type deliverySpy struct{ delivered, reconciled int }

func (s *deliverySpy) Deliver(context.Context, string) error { s.delivered++; return nil }
func (s *deliverySpy) Reconcile(context.Context) error       { s.reconciled++; return nil }
func TestNativeTaskRejectsUnauthenticatedWork(t *testing.T) {
	for _, test := range []struct {
		auth          error
		body          string
		status, calls int
	}{
		{errors.New("bad identity"), `{"reconcile":true}`, 401, 0},
		{nil, `{"event_id":"bad"}`, 400, 0},
		{nil, `{"reconcile":true}`, 204, 1},
	} {
		spy := new(deliverySpy)
		h := notificationTaskHandler(taskAuth{test.auth}, spy, slog.New(slog.NewTextHandler(io.Discard, nil)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "POST", "/tasks/notifications", strings.NewReader(test.body)))
		if w.Code != test.status || spy.reconciled+spy.delivered != test.calls {
			t.Fatal("task authorization or validation failed")
		}
	}
}

func (s *ingestSpy) Ingest(_ context.Context, e notifications.Event) error {
	s.calls++
	s.event = e
	return nil
}
func TestAltegioWebhookAuthenticatesBeforeQueuing(t *testing.T) {
	secret := strings.Repeat("a", 48)
	for _, test := range []struct {
		name, key, company, hook, status string
		want, calls                      int
	}{{"valid", secret, "1389810", "11111111-1111-4111-8111-111111111111", "create", 204, 1}, {"no capability", "", "1389810", "11111111-1111-4111-8111-111111111111", "create", 401, 0}, {"wrong location", secret, "3", "11111111-1111-4111-8111-111111111111", "create", 403, 0}, {"missing identity", secret, "1389810", "", "create", 400, 0}, {"unsupported status", secret, "1389810", "11111111-1111-4111-8111-111111111111", "bogus", 400, 0}} {
		t.Run(test.name, func(t *testing.T) {
			spy := new(ingestSpy)
			handler := notificationWebhookHandler(secret, "1389810", spy)
			r := httptest.NewRequestWithContext(context.Background(), "POST", "/webhooks/altegio?key="+test.key, strings.NewReader(`{"company_id":`+test.company+`,"resource":"record","resource_id":42,"status":"`+test.status+`","data":{"client":{"phone":"UNTRUSTED"}}}`))
			r.Header.Set("X-Hook-Id", test.hook)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != test.want || spy.calls != test.calls {
				t.Fatalf("status %d calls %d", w.Code, spy.calls)
			}
			if spy.calls > 0 && spy.event.RecordID != "42" {
				t.Fatal("record hint not preserved")
			}
		})
	}
}

func TestWhatsAppNotificationCommandLanguageIsExplicit(t *testing.T) {
	for _, test := range []struct {
		text, source, language string
		enabled, handled       bool
	}{
		{"/notifications", "", "en", true, true},
		{"/notifications ru", "hy", "ru", true, true},
		{"/notifications en", "ru", "en", true, true},
		{"/notifications_off", "hy", "hy", false, true},
		{"/notifications please book me", "en", "en", false, false},
		{"/notifications hy", "en", "en", false, false},
	} {
		enabled, lang, handled := whatsappNotificationPreference(test.text, test.source)
		if enabled != test.enabled || lang != test.language || handled != test.handled {
			t.Errorf("command %q incorrectly changed preference", test.text)
		}
	}
}
