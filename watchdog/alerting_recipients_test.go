package watchdog

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/provider/custom"
	"github.com/TwiN/gatus/v5/alerting/provider/line"
	"github.com/TwiN/gatus/v5/alerting/provider/plivo"
	"github.com/TwiN/gatus/v5/alerting/provider/signal"
	"github.com/TwiN/gatus/v5/alerting/provider/vonage"
	"github.com/TwiN/gatus/v5/client"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/gatus/v5/storage"
	"github.com/TwiN/gatus/v5/storage/store"
	"github.com/TwiN/gatus/v5/test"
)

const alwaysRejected = 1000

// recipientRecorder stands in for the API of a provider. It rejects as many requests per recipient as told, and records
// what the recipient got otherwise: T for TRIGGERED, R for RESOLVED.
type recipientRecorder struct {
	rejections map[string]int
	received   map[string]string
}

func (recorder *recipientRecorder) roundTrip(r *http.Request) *http.Response {
	body, _ := io.ReadAll(r.Body)
	statusCode, responseBody := http.StatusOK, `{"messages":[{"status":"0"}]}`
	for recipient := range recorder.received {
		if !strings.Contains(string(body), recipient) {
			continue
		}
		if recorder.rejections[recipient] > 0 {
			recorder.rejections[recipient]--
			// Vonage reports a rejected number with a status code of 200
			responseBody = `{"messages":[{"status":"7","error-text":"Number barred"}]}`
			if !strings.Contains(r.URL.Host, "nexmo") {
				statusCode = http.StatusBadRequest
			}
		} else if strings.Contains(string(body), "RESOLVED") {
			recorder.received[recipient] += "R"
		} else {
			recorder.received[recipient] += "T"
		}
	}
	return &http.Response{StatusCode: statusCode, Body: io.NopCloser(strings.NewReader(responseBody))}
}

func newRecipientRecorder(t *testing.T, recipients []string, rejections map[string]int) *recipientRecorder {
	recorder := &recipientRecorder{rejections: make(map[string]int), received: make(map[string]string)}
	for _, recipient := range recipients {
		recorder.received[recipient] = ""
		recorder.rejections[recipient] = rejections[recipient]
	}
	client.InjectHTTPClient(&http.Client{Transport: test.MockRoundTripper(recorder.roundTrip)})
	t.Cleanup(func() { client.InjectHTTPClient(nil) })
	return recorder
}

func (recorder *recipientRecorder) verify(t *testing.T, expected map[string]string) {
	t.Helper()
	for recipient, received := range recorder.received {
		if received != expected[recipient] {
			t.Errorf("expected recipient %s to receive '%s', got '%s'", recipient, expected[recipient], received)
		}
	}
}

func TestHandleAlerting_whenSomeRecipientsCannotBeReached(t *testing.T) {
	const a, b, c = "15550000001", "15550000002", "15550000003"
	scenarios := []struct {
		name       string
		recipients []string
		rejections map[string]int
		results    string // F for a failed evaluation, S for a successful one
		expected   map[string]string
	}{
		{name: "none-rejected", recipients: []string{a, b, c}, results: "FFFS", expected: map[string]string{a: "TR", b: "TR", c: "TR"}},
		{name: "first-rejected", recipients: []string{a, b, c}, rejections: map[string]int{a: alwaysRejected}, results: "FFFS", expected: map[string]string{b: "TR", c: "TR"}},
		{name: "middle-rejected", recipients: []string{a, b, c}, rejections: map[string]int{b: alwaysRejected}, results: "FFFS", expected: map[string]string{a: "TR", c: "TR"}},
		{name: "last-rejected", recipients: []string{a, b, c}, rejections: map[string]int{c: alwaysRejected}, results: "FFFS", expected: map[string]string{a: "TR", b: "TR"}},
		{name: "all-rejected", recipients: []string{a, b, c}, rejections: map[string]int{a: alwaysRejected, b: alwaysRejected, c: alwaysRejected}, results: "FFFS"},
		{name: "one-rejected-briefly", recipients: []string{a, b, c}, rejections: map[string]int{b: 2}, results: "FFFFS", expected: map[string]string{a: "TR", b: "TR", c: "TR"}},
		{name: "all-rejected-briefly", recipients: []string{a, b, c}, rejections: map[string]int{a: 1, b: 1, c: 1}, results: "FFFS", expected: map[string]string{a: "TR", b: "TR", c: "TR"}},
		{name: "resolved-before-the-retry", recipients: []string{a, b, c}, rejections: map[string]int{b: 1}, results: "FSF", expected: map[string]string{a: "TRT", b: "RT", c: "TRT"}},
		{name: "resolved-not-retried", recipients: []string{a, b, c}, rejections: map[string]int{b: 2}, results: "FSSSF", expected: map[string]string{a: "TRT", b: "T", c: "TRT"}},
		{name: "single-recipient", recipients: []string{a}, results: "FFFS", expected: map[string]string{a: "TR"}},
		{name: "single-recipient-rejected-briefly", recipients: []string{a}, rejections: map[string]int{a: 1}, results: "FFFS", expected: map[string]string{a: "TR"}},
	}
	for _, scenario := range scenarios {
		providers := map[alert.Type]*alerting.Config{
			alert.TypeLine:   {Line: &line.AlertProvider{DefaultConfig: line.Config{ChannelAccessToken: "token", UserIDs: scenario.recipients}}},
			alert.TypePlivo:  {Plivo: &plivo.AlertProvider{DefaultConfig: plivo.Config{AuthID: "id", AuthToken: "token", From: "1", To: scenario.recipients}}},
			alert.TypeSignal: {Signal: &signal.AlertProvider{DefaultConfig: signal.Config{ApiURL: "http://signal.example.org", Number: "1", Recipients: scenario.recipients}}},
			alert.TypeVonage: {Vonage: &vonage.AlertProvider{DefaultConfig: vonage.Config{APIKey: "key", APISecret: "secret", From: "gatus", To: scenario.recipients}}},
		}
		for alertType, alertingConfig := range providers {
			t.Run(scenario.name+"/"+string(alertType), func(t *testing.T) {
				recorder := newRecipientRecorder(t, scenario.recipients, scenario.rejections)
				enabled := true
				ep := &endpoint.Endpoint{
					Name:   "name",
					URL:    "https://example.com",
					Alerts: []*alert.Alert{{Type: alertType, Enabled: &enabled, SendOnResolved: &enabled, FailureThreshold: 1, SuccessThreshold: 1}},
				}
				for _, result := range scenario.results {
					HandleAlerting(ep, &endpoint.Result{Success: result == 'S'}, alertingConfig)
				}
				recorder.verify(t, scenario.expected)
			})
		}
	}
}

func TestHandleAlerting_whenReminderIsDueWhileRecipientIsUnreached(t *testing.T) {
	const a, b = "15550000001", "15550000002"
	recorder := newRecipientRecorder(t, []string{a, b}, map[string]int{b: alwaysRejected})
	alertingConfig := &alerting.Config{Vonage: &vonage.AlertProvider{DefaultConfig: vonage.Config{APIKey: "key", APISecret: "secret", From: "gatus", To: []string{a, b}}}}
	ep := &endpoint.Endpoint{
		Name:   "name",
		URL:    "https://example.com",
		Alerts: []*alert.Alert{{Type: alert.TypeVonage, FailureThreshold: 1, SuccessThreshold: 1, MinimumReminderInterval: time.Hour}},
	}
	fail := func() { HandleAlerting(ep, &endpoint.Result{Success: false}, alertingConfig) }
	fail()
	fail()
	recorder.verify(t, map[string]string{a: "T"})

	// The retry reaches the second recipient, and must neither notify the first one nor delay its reminder
	recorder.rejections[b] = 0
	lastReminderSent := time.Now().Add(-30 * time.Minute)
	ep.LastReminderSent = lastReminderSent
	fail()
	recorder.verify(t, map[string]string{a: "T", b: "T"})
	if !ep.LastReminderSent.Equal(lastReminderSent) {
		t.Error("expected the retry not to change the time of the last reminder")
	}

	// A due reminder goes to everyone, and the recipient it doesn't reach is retried alone
	ep.LastReminderSent = time.Now().Add(-2 * time.Hour)
	recorder.rejections[b] = 1
	fail()
	recorder.verify(t, map[string]string{a: "TT", b: "T"})
	fail()
	fail()
	recorder.verify(t, map[string]string{a: "TT", b: "TT"})
}

func TestHandleAlerting_whenReminderReachesNobodyWhileRecipientIsUnreached(t *testing.T) {
	const a, b = "15550000001", "15550000002"
	recorder := newRecipientRecorder(t, []string{a, b}, map[string]int{b: 2})
	alertingConfig := &alerting.Config{
		Custom: &custom.AlertProvider{DefaultConfig: custom.Config{URL: "http://custom.example.org"}},
		Vonage: &vonage.AlertProvider{DefaultConfig: vonage.Config{APIKey: "key", APISecret: "secret", From: "gatus", To: []string{a, b}}},
	}
	ep := &endpoint.Endpoint{
		Name: "name",
		URL:  "https://example.com",
		Alerts: []*alert.Alert{
			{Type: alert.TypeVonage, FailureThreshold: 1, SuccessThreshold: 1, MinimumReminderInterval: time.Hour},
			{Type: alert.TypeCustom, FailureThreshold: 1, SuccessThreshold: 1, MinimumReminderInterval: time.Hour},
		},
	}
	fail := func() { HandleAlerting(ep, &endpoint.Result{Success: false}, alertingConfig) }
	fail()
	recorder.verify(t, map[string]string{a: "T"})

	// The reminder of the custom alert succeeds, which means that the one of the Vonage alert isn't due anymore either
	recorder.rejections[a] = 1
	ep.LastReminderSent = time.Now().Add(-2 * time.Hour)
	fail()
	recorder.verify(t, map[string]string{a: "T"})
	fail()
	recorder.verify(t, map[string]string{a: "T", b: "T"})
}

// A result pushed to an external endpoint can resolve the alert while a retry is in flight. If that retry fails, it leaves
// its recipients behind on the resolved alert.
func TestHandleAlerting_whenRecipientIsLeftOverFromResolvedAlert(t *testing.T) {
	const a, b = "15550000001", "15550000002"
	recorder := newRecipientRecorder(t, []string{a, b}, nil)
	alertingConfig := &alerting.Config{Vonage: &vonage.AlertProvider{DefaultConfig: vonage.Config{APIKey: "key", APISecret: "secret", From: "gatus", To: []string{a, b}}}}
	ep := &endpoint.Endpoint{
		Name:   "name",
		URL:    "https://example.com",
		Alerts: []*alert.Alert{{Type: alert.TypeVonage, FailureThreshold: 1, SuccessThreshold: 1, UnreachedRecipients: []string{b}}},
	}
	HandleAlerting(ep, &endpoint.Result{Success: false}, alertingConfig)
	recorder.verify(t, map[string]string{a: "T", b: "T"})
}

func TestHandleAlerting_whenRestartedWhileRecipientIsUnreached(t *testing.T) {
	const a, b = "15550000001", "15550000002"
	scenarios := []struct {
		name          string
		rejections    map[string]int
		beforeRestart string // F for a failed evaluation, S for a successful one
		persisted     bool
		expected      map[string]string // after the restart, two failed and two successful evaluations
	}{
		{name: "none-unreached", beforeRestart: "FF", persisted: true, expected: map[string]string{a: "TR", b: "TR"}},
		{name: "one-unreached", rejections: map[string]int{b: 2}, beforeRestart: "FF", expected: map[string]string{a: "TTR", b: "TR"}},
		{name: "one-unreached-and-successful-evaluation", rejections: map[string]int{b: 2}, beforeRestart: "FFS", expected: map[string]string{a: "TTR", b: "TR"}},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			// The memory store doesn't persist triggered alerts
			storageConfig := &storage.Config{Type: storage.TypeSQLite, Path: filepath.Join(t.TempDir(), "data.db")}
			if err := storageConfig.ValidateAndSetDefaults(); err != nil {
				t.Fatal(err)
			}
			if err := store.Initialize(storageConfig); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				store.Get().Close()
				_ = store.Initialize(nil)
			})
			recorder := newRecipientRecorder(t, []string{a, b}, scenario.rejections)
			alertingConfig := &alerting.Config{Vonage: &vonage.AlertProvider{DefaultConfig: vonage.Config{APIKey: "key", APISecret: "secret", From: "gatus", To: []string{a, b}}}}
			enabled := true
			evaluate := func(ep *endpoint.Endpoint, results string) {
				for _, result := range results {
					HandleAlerting(ep, &endpoint.Result{Success: result == 'S'}, alertingConfig)
				}
			}
			newEndpoint := func() *endpoint.Endpoint {
				return &endpoint.Endpoint{
					Name:   "name",
					URL:    "https://example.com",
					Alerts: []*alert.Alert{{Type: alert.TypeVonage, SendOnResolved: &enabled, FailureThreshold: 1, SuccessThreshold: 2}},
				}
			}
			evaluate(newEndpoint(), scenario.beforeRestart)

			ep := newEndpoint()
			persisted, _, _, err := store.Get().GetTriggeredEndpointAlert(ep, ep.Alerts[0])
			if err != nil {
				t.Fatal(err)
			}
			if persisted != scenario.persisted {
				t.Errorf("expected persisted to be %v, got %v", scenario.persisted, persisted)
			}
			ep.Alerts[0].Triggered = persisted
			evaluate(ep, "FFSS")
			recorder.verify(t, scenario.expected)
		})
	}
}
