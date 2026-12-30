// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"errors"
	"testing"
)

func TestClassifyNotificationSendRetryableFailure(t *testing.T) {
	state, messageID, code := classifyNotificationSend("", &NotificationFailure{Code: " missing access "})
	if state != "failed" || messageID != "" || code != "missing access" {
		t.Fatalf("definite failure = %q, %q, %q", state, messageID, code)
	}
	state, messageID, code = classifyNotificationSend("", ErrNotificationDefiniteFailure)
	if state != "failed" || messageID != "" || code != "rejected" {
		t.Fatalf("bare definite failure = %q, %q, %q", state, messageID, code)
	}
	state, messageID, code = classifyNotificationSend("", errors.New("timeout"))
	if state != "held" || messageID != "" || code != "ambiguous" {
		t.Fatalf("ambiguous failure = %q, %q, %q", state, messageID, code)
	}
	state, messageID, code = classifyNotificationSend("message-1", nil)
	if state != "sent" || messageID != "message-1" || code != "" {
		t.Fatalf("sent = %q, %q, %q", state, messageID, code)
	}
}

func TestNotificationClaimExpiryOutlivesSendBound(t *testing.T) {
	if notificationClaimExpiry <= notificationSendTimeout {
		t.Fatalf("claim expiry %v must exceed send bound %v", notificationClaimExpiry, notificationSendTimeout)
	}
	if notificationMaxAttempts < 2 {
		t.Fatalf("retry attempts = %d", notificationMaxAttempts)
	}
}
