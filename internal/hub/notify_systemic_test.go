package hub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestSystemicFaultNotification (#390): the systemic_fault feed event is
// one urgent notification, on every channel by default, naming the cause;
// a cleared fault and a skipped PR check notify nobody.
func TestSystemicFaultNotification(t *testing.T) {
	ev := feedEv("alpha", "systemic_fault", "", `{"kind":"provider","faultClass":"exogenous","faultCause":"provider","count":3,"until":"2026-12-24T10:00:00Z"}`)
	assert.Equal(t, KindSystemicFault, NotificationKindOf(ev))
	assert.True(t, IsUrgentKind(KindSystemicFault))
	s := DefaultNotificationSettings()
	assert.Equal(t, []string{ChannelPush, ChannelSlack, ChannelDesktop}, s.Route("alpha", KindSystemicFault, time.Now()))
	n := eventNotification(ChannelSlack, KindSystemicFault, ev)
	assert.Equal(t, "Systemic fault: provider", n.Title)
	assert.Contains(t, n.Body, "new dispatches for it are held")
	alertOnly := eventNotification(ChannelSlack, KindSystemicFault, feedEv("alpha", "systemic_fault", "", `{"faultCause":"network","count":3}`))
	assert.Contains(t, alertOnly.Body, "no dispatch held")
	assert.Empty(t, NotificationKindOf(feedEv("alpha", "systemic_fault_cleared", "", "")))
	assert.Empty(t, NotificationKindOf(feedEv("alpha", "pr_check_skipped", "ENG-1", "")))
}
