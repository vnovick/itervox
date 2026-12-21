package hub

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMemberActionsNameThePerson (#375): a member action WithCaller names
// the person in the hub caller header, which a real member trusts from
// the hub's own member token and records as who halted ("hub:<name>").
// Without it the member records the hub's token; a name the member does
// not accept is not trusted.
func TestMemberActionsNameThePerson(t *testing.T) {
	alpha := newFakeMember(t, "alpha", time.Now().Add(-time.Hour))
	reg := &memberList{}
	reg.add(alpha.rec)
	ch := &fakeInteractive{}
	th := startTestHub(t, Config{Members: reg.list, Channels: []Channel{ch}})
	waitProxied(t, th, "alpha")
	eventually(t, 5*time.Second, func() bool { act, _ := ch.get(); return act != nil }, "the channel runs")
	act, _ := ch.get()
	ref, ok := act.Member("alpha")
	require.True(t, ok)

	for _, caller := range []string{"slack:U0ALLOWED", "", "bad\nname"} {
		ctx := t.Context()
		if caller != "" {
			ctx = WithCaller(ctx, caller)
		}
		status, _, err := act.Call(ctx, ref, http.MethodPost, "/api/v1/halt", map[string]string{"reason": "loop"})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, status)
	}
	halts := alpha.disp.haltsSeen()
	require.Len(t, halts, 3)
	assert.Equal(t, [2]string{"loop", "hub:slack:U0ALLOWED"}, halts[0], "the person the hub names")
	assert.Regexp(t, `^dashboard:\S+$`, halts[1][1], "no person: the hub's own token")
	assert.Equal(t, halts[1], halts[2], "a name the member does not accept is not trusted")
}
