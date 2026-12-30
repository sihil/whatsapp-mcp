package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	tCommunity = "120363000000000100@g.us"
	tAnnounce  = "120363000000000101@g.us"
	tSubgroup  = "120363000000000102@g.us"
	tHidden    = "120363000000000103@g.us"
	tStandard  = "120363000000000104@g.us"
)

type linkRow struct {
	parent                      string
	isCommunity, isAnnouncement bool
	name                        string
}

func groupLink(t *testing.T, s *MessageStore, jid string) linkRow {
	t.Helper()
	var r linkRow
	if err := s.db.QueryRow(
		"SELECT parent_jid, is_community, is_announcement, name FROM group_links WHERE group_jid = ?", jid,
	).Scan(&r.parent, &r.isCommunity, &r.isAnnouncement, &r.name); err != nil {
		t.Fatalf("group_links row for %s: %v", jid, err)
	}
	return r
}

func groupInfo(jid, name, parent string, isCommunity, isAnnouncement bool) *types.GroupInfo {
	info := &types.GroupInfo{JID: parsed(jid)}
	info.Name = name
	info.IsParent = isCommunity
	info.IsDefaultSubGroup = isAnnouncement
	if parent != "" {
		info.LinkedParentJID = parsed(parent)
	}
	return info
}

func linkTarget(jid, name string, isAnnouncement bool) *types.GroupLinkTarget {
	target := &types.GroupLinkTarget{JID: parsed(jid)}
	target.Name = name
	target.IsDefaultSubGroup = isAnnouncement
	return target
}

func TestPutGroupInfoRecordsCommunityStructure(t *testing.T) {
	s := newMutationStore(t)
	for _, info := range []*types.GroupInfo{
		groupInfo(tCommunity, "Edinburgh", "", true, false),
		groupInfo(tAnnounce, "Edinburgh announcements", tCommunity, false, true),
		groupInfo(tSubgroup, "Corstorphine", tCommunity, false, false),
		groupInfo(tStandard, "Book club", "", false, false),
	} {
		must(t, s.PutGroupInfo(info))
	}
	cases := map[string]linkRow{
		tCommunity: {"", true, false, "Edinburgh"},
		tAnnounce:  {tCommunity, false, true, "Edinburgh announcements"},
		tSubgroup:  {tCommunity, false, false, "Corstorphine"},
		tStandard:  {"", false, false, "Book club"},
	}
	for jid, want := range cases {
		if got := groupLink(t, s, jid); got != want {
			t.Errorf("%s = %+v, want %+v", jid, got, want)
		}
	}

	// A later snapshot that knows no name must not blank the stored one.
	must(t, s.PutGroupInfo(groupInfo(tSubgroup, "", tCommunity, false, false)))
	if got := groupLink(t, s, tSubgroup).name; got != "Corstorphine" {
		t.Errorf("name blanked: %q", got)
	}
}

type fakeGroupLister struct {
	joined           []*types.GroupInfo
	subGroups        map[string][]*types.GroupLinkTarget
	failures         map[string]error
	asked            []string
	communityMembers map[string][]types.JID
	memberFailures   map[string]error
}

func (f *fakeGroupLister) GetLinkedGroupsParticipants(_ context.Context, community types.JID) ([]types.JID, error) {
	if err := f.memberFailures[community.String()]; err != nil {
		return nil, err
	}
	return f.communityMembers[community.String()], nil
}

func (f *fakeGroupLister) GetJoinedGroups(context.Context) ([]*types.GroupInfo, error) {
	return f.joined, nil
}

func (f *fakeGroupLister) GetSubGroups(_ context.Context, community types.JID) ([]*types.GroupLinkTarget, error) {
	f.asked = append(f.asked, community.String())
	if err := f.failures[community.String()]; err != nil {
		return nil, err
	}
	subs, ok := f.subGroups[community.String()]
	if !ok {
		return nil, errors.New("not a member")
	}
	return subs, nil
}

// A community the account is in only through a subgroup still has its
// subgroups recorded, including the ones the account is not in.
func TestSyncGroupLinks(t *testing.T) {
	s := newMutationStore(t)
	lister := &fakeGroupLister{
		joined: []*types.GroupInfo{
			groupInfo(tSubgroup, "Corstorphine", tCommunity, false, false),
			groupInfo(tStandard, "Book club", "", false, false),
		},
		subGroups: map[string][]*types.GroupLinkTarget{
			tCommunity: {
				linkTarget(tAnnounce, "Edinburgh announcements", true),
				linkTarget(tSubgroup, "Corstorphine", false),
				linkTarget(tHidden, "Leith", false),
			},
		},
	}
	recorded, remaining, err := syncGroupLinks(context.Background(), lister, fakeLIDMapper{}, s, t0, noPauses)
	if err != nil {
		t.Fatalf("syncGroupLinks: %v", err)
	}
	if recorded != 1 || remaining != 0 || len(lister.asked) != 1 || lister.asked[0] != tCommunity {
		t.Errorf("recorded %d, remaining %d, asked %v", recorded, remaining, lister.asked)
	}
	if !groupLink(t, s, tCommunity).isCommunity {
		t.Error("community not marked")
	}
	if got := groupLink(t, s, tHidden); got.parent != tCommunity || got.name != "Leith" {
		t.Errorf("subgroup the account is not in = %+v", got)
	}
	if !groupLink(t, s, tAnnounce).isAnnouncement {
		t.Error("announcement group not marked")
	}
	if got := groupLink(t, s, tStandard).parent; got != "" {
		t.Errorf("standalone group given a parent %q", got)
	}
}

func TestApplyGroupLinkChanges(t *testing.T) {
	s := newMutationStore(t)
	ctx := context.Background()
	must(t, s.PutGroupInfo(groupInfo(tSubgroup, "Corstorphine", tCommunity, false, false)))
	admin := jidPtr(tPeer)

	cases := []struct {
		name       string
		info       events.GroupInfo
		group      string
		wantParent string
		wantEvent  groupEvent
	}{
		{
			name: "subgroup linked, seen from the community",
			info: events.GroupInfo{JID: parsed(tCommunity), Timestamp: t0, Sender: admin,
				Link: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, Group: *linkTarget(tHidden, "Leith", false)}},
			group: tHidden, wantParent: tCommunity,
			wantEvent: groupEvent{tCommunity, "link", tHidden, tPeer, "", t0},
		},
		{
			name: "group linked to a community, seen from the group",
			info: events.GroupInfo{JID: parsed(tStandard), Timestamp: t0, Sender: admin,
				Link: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeParent, Group: *linkTarget(tCommunity, "Edinburgh", false)}},
			group: tStandard, wantParent: tCommunity,
			wantEvent: groupEvent{tCommunity, "link", tStandard, tPeer, "", t0},
		},
		{
			name: "sibling linked, parent taken from the group the event is about",
			info: events.GroupInfo{JID: parsed(tSubgroup), Timestamp: t0,
				Link: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSibling, Group: *linkTarget(tAnnounce, "News", true)}},
			group: tAnnounce, wantParent: tCommunity,
			wantEvent: groupEvent{tCommunity, "link", tAnnounce, "", "", t0},
		},
		{
			name: "subgroup unlinked",
			info: events.GroupInfo{JID: parsed(tCommunity), Timestamp: t0, Sender: admin,
				Unlink: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, UnlinkReason: types.GroupUnlinkReasonDefault,
					Group: *linkTarget(tHidden, "", false)}},
			group: tHidden, wantParent: "",
			wantEvent: groupEvent{tCommunity, "unlink", tHidden, tPeer, "unlinked", t0},
		},
		{
			name: "community deleted",
			info: events.GroupInfo{JID: parsed(tStandard), Timestamp: t0,
				Unlink: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeParent, UnlinkReason: types.GroupUnlinkReasonDelete,
					Group: *linkTarget(tCommunity, "", false)}},
			group: tStandard, wantParent: "",
			wantEvent: groupEvent{tCommunity, "unlink", tStandard, "", "community deleted", t0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ApplyGroupLinkChanges(ctx, groupLIDs, &tc.info)
			if err != nil {
				t.Fatalf("ApplyGroupLinkChanges: %v", err)
			}
			assertGroupEvents(t, got, []groupEvent{tc.wantEvent})
			if parent := groupLink(t, s, tc.group).parent; parent != tc.wantParent {
				t.Errorf("parent of %s = %q, want %q", tc.group, parent, tc.wantParent)
			}
		})
	}

	// An unlink naming a different community leaves the stored link alone.
	stale := events.GroupInfo{JID: parsed("120363000000000999@g.us"), Timestamp: t0,
		Unlink: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, Group: *linkTarget(tSubgroup, "", false)}}
	if _, err := s.ApplyGroupLinkChanges(ctx, groupLIDs, &stale); err != nil {
		t.Fatal(err)
	}
	if parent := groupLink(t, s, tSubgroup).parent; parent != tCommunity {
		t.Errorf("unlink from another community cleared the link: %q", parent)
	}
}

type fakeContactGetter map[string]types.ContactInfo

func (f fakeContactGetter) GetContact(_ context.Context, jid types.JID) (types.ContactInfo, error) {
	return f[jid.String()], nil
}

func TestCommunityMember(t *testing.T) {
	contacts := fakeContactGetter{tOther: {Found: true, FullName: "Other Person"}}
	member, names := communityMember(context.Background(), groupLIDs, contacts, parsed(tLIDOther))
	if member.JID != tOther || member.PhoneNumber != "15550001002" || member.DisplayName != "Other Person" {
		t.Errorf("member = %+v", member)
	}
	if names == nil || names.JID != tOther {
		t.Errorf("learned names = %+v", names)
	}
}

func communitiesLister(jids ...string) *fakeGroupLister {
	lister := &fakeGroupLister{subGroups: map[string][]*types.GroupLinkTarget{}, failures: map[string]error{}}
	for _, jid := range jids {
		lister.joined = append(lister.joined, groupInfo(jid, "", "", true, false))
		lister.subGroups[jid] = nil
	}
	return lister
}

// Asking WhatsApp for every community's subgroups on every connect gets the
// account rate limited: the lookups are paced, a 429 ends the pass, and a
// community synced within a day is not asked again.
func TestSyncGroupLinksPacesAndStopsWhenRateLimited(t *testing.T) {
	s := newMutationStore(t)
	ctx := context.Background()
	first, second, third := "120363000000000201@g.us", "120363000000000202@g.us", "120363000000000203@g.us"
	lister := communitiesLister(first, second, third)
	lister.failures[second] = whatsmeow.ErrIQRateOverLimit
	var pauses []time.Duration

	recorded, remaining, err := syncGroupLinks(ctx, lister, fakeLIDMapper{}, s, t0, recordPauses(&pauses))
	if !errors.Is(err, errSubGroupsRateLimited) {
		t.Fatalf("err = %v, want rate limited", err)
	}
	if recorded != 1 || remaining != 2 || len(lister.asked) != 2 {
		t.Errorf("recorded %d, remaining %d, asked %v", recorded, remaining, lister.asked)
	}
	// A short pause between one community's subgroups and members, and the
	// community gap before the next community's subgroups.
	if want := []time.Duration{time.Second, time.Minute}; !slices.Equal(pauses, want) {
		t.Errorf("pauses = %v, want %v", pauses, want)
	}

	delete(lister.failures, second)
	lister.asked = nil
	recorded, remaining, err = syncGroupLinks(ctx, lister, fakeLIDMapper{}, s, t0.Add(time.Hour), noPauses)
	if err != nil || recorded != 2 || remaining != 0 {
		t.Fatalf("retry: recorded %d, remaining %d, err %v", recorded, remaining, err)
	}
	if len(lister.asked) != 2 || lister.asked[0] == first {
		t.Errorf("retry asked %v; the community synced an hour ago should be skipped", lister.asked)
	}

	lister.asked = nil
	if _, _, err := syncGroupLinks(ctx, lister, fakeLIDMapper{}, s, t0.Add(25*time.Hour), noPauses); err != nil {
		t.Fatal(err)
	}
	if len(lister.asked) != 3 {
		t.Errorf("a day later asked %v, want all three again", lister.asked)
	}
}

func isMember(t *testing.T, s *MessageStore, jid string) bool {
	t.Helper()
	var member bool
	if err := s.db.QueryRow("SELECT is_member FROM group_links WHERE group_jid = ?", jid).Scan(&member); err != nil {
		t.Fatalf("is_member of %s: %v", jid, err)
	}
	return member
}

// Every sync replaces membership with the joined list: a subgroup listed
// only through its community is not joined, and a group left since the last
// sync stops being joined.
func TestSyncGroupLinksRecordsMembership(t *testing.T) {
	s := newMutationStore(t)
	ctx := context.Background()
	lister := &fakeGroupLister{
		joined: []*types.GroupInfo{
			groupInfo(tSubgroup, "Corstorphine", tCommunity, false, false),
			groupInfo(tStandard, "Book club", "", false, false),
		},
		subGroups: map[string][]*types.GroupLinkTarget{
			tCommunity: {linkTarget(tSubgroup, "Corstorphine", false), linkTarget(tHidden, "Leith", false)},
		},
	}
	if _, _, err := syncGroupLinks(ctx, lister, fakeLIDMapper{}, s, t0, noPauses); err != nil {
		t.Fatal(err)
	}
	if !isMember(t, s, tSubgroup) || !isMember(t, s, tStandard) {
		t.Error("joined groups not marked as joined")
	}
	if isMember(t, s, tHidden) || isMember(t, s, tCommunity) {
		t.Error("groups known only through the community marked as joined")
	}

	lister.joined = lister.joined[:1]
	if _, _, err := syncGroupLinks(ctx, lister, fakeLIDMapper{}, s, t0.Add(time.Hour), noPauses); err != nil {
		t.Fatal(err)
	}
	if isMember(t, s, tStandard) {
		t.Error("a group left since the last sync is still marked as joined")
	}
	if !isMember(t, s, tSubgroup) {
		t.Error("a group still joined lost its flag")
	}
}

func TestApplyOwnMembership(t *testing.T) {
	s := newMutationStore(t)
	must(t, s.PutSubGroups(parsed(tCommunity), []*types.GroupLinkTarget{linkTarget(tHidden, "Leith", false)}))
	must(t, s.PutGroupInfo(groupInfo(tStandard, "Book club", "", false, false)))

	must(t, s.ApplyOwnMembership([]groupEvent{
		{tHidden, "join", tMe, tPeer, "added", t0},
		{tStandard, "leave", tMe, tMe, "left", t0},
		{tSubgroup, "join", tOther, "", "", t0}, // someone else's change
	}, tMe))
	if !isMember(t, s, tHidden) {
		t.Error("being added did not mark the group as joined")
	}
	if isMember(t, s, tStandard) {
		t.Error("leaving did not clear the flag")
	}
	var n int
	s.db.QueryRow("SELECT COUNT(*) FROM group_links WHERE group_jid = ?", tSubgroup).Scan(&n)
	if n != 0 {
		t.Error("another person's join created a row")
	}
}

// A store whose group_links predates is_member gains the column.
func TestMigrateGroupLinksAddsMembership(t *testing.T) {
	t.Chdir(t.TempDir())
	must(t, os.MkdirAll("store", 0755))
	db, err := sql.Open("sqlite3", "file:store/messages.db")
	must(t, err)
	_, err = db.Exec(`CREATE TABLE group_links (group_jid TEXT PRIMARY KEY, parent_jid TEXT NOT NULL DEFAULT '',
		is_community INTEGER NOT NULL DEFAULT 0, is_announcement INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL DEFAULT '');
		INSERT INTO group_links (group_jid) VALUES ('` + tStandard + `')`)
	must(t, err)
	db.Close()

	s, err := NewMessageStore()
	if err != nil {
		t.Fatalf("NewMessageStore on an older group_links: %v", err)
	}
	defer s.Close()
	if isMember(t, s, tStandard) {
		t.Error("existing rows should start as not joined until the next sync")
	}
}

var noPauses = lookupPacing{sleep: func(time.Duration) {}}

func recordPauses(into *[]time.Duration) lookupPacing {
	return lookupPacing{lookup: time.Second, community: time.Minute, sleep: func(d time.Duration) { *into = append(*into, d) }}
}

// Each rate-limited pass doubles the gap between communities, up to the
// retry interval, so the pace settles below WhatsApp's limit.
func TestCommunityGapBacksOff(t *testing.T) {
	gap := initialCommunityGap
	var got []time.Duration
	for range 6 {
		gap = backOffCommunityGap(gap)
		got = append(got, gap)
	}
	want := []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	if !slices.Equal(got, want) {
		t.Errorf("gaps = %v, want %v", got, want)
	}
}
