package main

import (
	"os"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const bundlePath = "/v/t62.15575-24/123_n.enc?ccb=11-4&oh=01_sig&oe=6B150DBA&_nc_sid=5e03e0"

func historyBundle() *waE2E.Message {
	return &waE2E.Message{MessageHistoryBundle: &waE2E.MessageHistoryBundle{
		Mimetype:      proto.String("application/x-protobuf"),
		FileSHA256:    []byte{1},
		MediaKey:      []byte{2},
		FileEncSHA256: []byte{3},
		DirectPath:    proto.String(bundlePath),
		MessageHistoryMetadata: &waE2E.MessageHistoryMetadata{
			OldestMessageTimestampInBundle: proto.Int64(1763856000),
			MessageCount:                   proto.Int64(120),
		},
	}}
}

func TestHistoryBundleIsKeptAsMedia(t *testing.T) {
	got := extractMediaInfo(historyBundle())
	if got.Type != "history_bundle" || got.MimeType != "application/x-protobuf" ||
		got.URL != "https://mmg.whatsapp.net"+bundlePath ||
		string(got.MediaKey) != "\x02" || string(got.FileSHA256) != "\x01" || string(got.FileEncSHA256) != "\x03" {
		t.Errorf("extractMediaInfo = %+v", got)
	}
	if got.Filename == "" {
		t.Error("no filename for the cache")
	}
	if directPathFromURL(got.URL) != bundlePath {
		t.Errorf("direct path = %q", directPathFromURL(got.URL))
	}
}

func TestHistoryBundleDownloadsWithHistoryKeys(t *testing.T) {
	if whatsmeowMediaTypes["history_bundle"] != whatsmeow.MediaHistory {
		t.Errorf("media type = %q", whatsmeowMediaTypes["history_bundle"])
	}
}

func TestHistoryBundleIsPrefetched(t *testing.T) {
	t.Chdir(t.TempDir())
	s := newMutationStore(t)
	must(t, s.StoreChat(tChatGrp, "", t0))
	must(t, s.StoreMessage("BUNDLE", tChatGrp, tPeer, "", t0, false, extractMediaInfo(historyBundle())))
	if got := candidateIDs(t, s); len(got) != 1 || got[0] != "BUNDLE" {
		t.Errorf("candidates = %v", got)
	}
}

func TestHistoryBundleMessageIsSavedWhole(t *testing.T) {
	t.Chdir(t.TempDir())
	msg := historyBundle()
	must(t, saveHistoryBundle(tChatGrp, "BUNDLE", msg))
	raw, err := os.ReadFile(historyBundlePath(tChatGrp, "BUNDLE"))
	must(t, err)
	var back waE2E.Message
	must(t, proto.Unmarshal(raw, &back))
	if back.GetMessageHistoryBundle().GetMessageHistoryMetadata().GetMessageCount() != 120 {
		t.Errorf("saved bundle lost its metadata: %v", &back)
	}
}

func TestOtherMessagesAreNotSavedAsBundles(t *testing.T) {
	t.Chdir(t.TempDir())
	must(t, saveHistoryBundle(tChatGrp, "TEXT", &waE2E.Message{Conversation: proto.String("hi")}))
	if _, err := os.Stat(historyBundlePath(tChatGrp, "TEXT")); !os.IsNotExist(err) {
		t.Error("a text message was saved as a history bundle")
	}
}

func TestHistoryBundleIsDownloadableWithoutAFileLength(t *testing.T) {
	if err := checkDownloadable(extractMediaInfo(historyBundle())); err != nil {
		t.Errorf("bundle refused: %v", err)
	}
	if err := checkDownloadable(mediaInfo{Type: "image", URL: signedURL}); err == nil {
		t.Error("media without keys accepted")
	}
}
