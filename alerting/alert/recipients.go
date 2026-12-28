package alert

import (
	"errors"
	"fmt"

	"github.com/TwiN/logr"
)

// SendToEachRecipient calls send once per recipient, for the providers that need one request per recipient.
//
// A recipient that fails doesn't prevent the next ones from being notified. An error is returned only if nobody was
// reached. If only some were reached, the others are stored in UnreachedRecipients, and as long as that is set, only
// they are notified. RESOLVED notifications always go to everyone, and aren't retried.
func (alert *Alert) SendToEachRecipient(recipients []string, resolved bool, send func(recipient string) error) error {
	if !resolved && len(alert.UnreachedRecipients) > 0 {
		recipients = alert.UnreachedRecipients
	}
	var unreached []string
	var errs []error
	for _, recipient := range recipients {
		if err := send(recipient); err != nil {
			unreached = append(unreached, recipient)
			errs = append(errs, fmt.Errorf("recipient %s: %w", recipient, err))
		}
	}
	err := errors.Join(errs...)
	if len(unreached) == len(recipients) {
		return err
	}
	if err != nil {
		logr.Errorf("[alert.SendToEachRecipient] Failed to send %s alert to %d of %d recipients: %s", alert.Type, len(unreached), len(recipients), err.Error())
	}
	if !resolved {
		alert.UnreachedRecipients = unreached
	}
	return nil
}
