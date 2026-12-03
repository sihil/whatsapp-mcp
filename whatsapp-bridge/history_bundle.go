package main

import (
	"os"
	"path/filepath"
	"time"

	waProto "go.mau.fi/whatsmeow/binary/proto"
	"google.golang.org/protobuf/proto"
)

// A group admin can share recent history with someone who joins. It arrives
// as one MessageHistoryBundle message: an encrypted file on the media servers
// plus metadata about the messages in it. whatsmeow neither downloads nor
// decodes it, and the file's format is undocumented, so the bundle is stored
// as media (downloaded on arrival like any attachment, before its URL
// expires) and the message itself is saved whole for decoding later.

const mediaServer = "https://mmg.whatsapp.net"

func historyBundleInfo(b *waProto.MessageHistoryBundle) mediaInfo {
	return mediaInfo{
		Type:          "history_bundle",
		Filename:      "history_" + time.Now().Format("20060102_150405") + ".bin",
		MimeType:      b.GetMimetype(),
		URL:           mediaServer + b.GetDirectPath(),
		MediaKey:      b.GetMediaKey(),
		FileSHA256:    b.GetFileSHA256(),
		FileEncSHA256: b.GetFileEncSHA256(),
	}
}

func historyBundlePath(chatJID, messageID string) string {
	return filepath.Join("store", "history_bundles", safePathPart(chatJID), safePathPart(messageID)+".pb")
}

// saveHistoryBundle writes msg to historyBundlePath when it is a history
// bundle, and does nothing otherwise.
func saveHistoryBundle(chatJID, messageID string, msg *waProto.Message) error {
	if msg.GetMessageHistoryBundle() == nil {
		return nil
	}
	raw, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	path := historyBundlePath(chatJID, messageID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0600)
}
