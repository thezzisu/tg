// Package export writes a complete chat archive: chat.txt, chat.csv and
// chat.json, plus the chat's cached media (images, videos, stickers, files)
// and voice messages under media/.
package export

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/thezzisu/tg/v2/internal/contacts"
	"github.com/thezzisu/tg/v2/internal/decode"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/msgdb"
	"github.com/thezzisu/tg/v2/internal/resolve"
	"github.com/thezzisu/tg/v2/internal/store"
	"github.com/thezzisu/tg/v2/internal/tgtime"
)

// Options selects the chat and where its archive goes.
type Options struct {
	// Session is a session id or display name.
	Session   string
	OutputDir string
	Jobs      int
	Env       env.Env
}

// ArchiveFile is one written text export.
type ArchiveFile struct {
	// Format is txt, csv or json.
	Format string
	Path   string
}

// Report is what an export wrote. Warnings about media that could not be
// saved go to stderr while it runs.
type Report struct {
	Username    string
	DisplayName string
	Messages    int
	// Media holds every media/attachment outcome: cached media & missing/ambiguous
	// attachments first, then voice outcomes. Only MediaWritten outcomes wrote a file.
	Media []MediaOutcome
	Files []ArchiveFile
}

// message is one archived message with the raw fields media planning needs.
type message struct {
	Time      string `json:"time"`
	Timestamp int64  `json:"timestamp"`
	Sender    string `json:"sender"`
	Type      int64  `json:"type"`
	TypeName  string `json:"type_name"`
	Content   string `json:"content"`

	localID     int64
	rawBody     string
	packed      []byte
	recordDir   string
	attachments []decode.Attachment
}

// Run exports one chat. It fails without creating OutputDir when the chat
// has no messages.
func Run(st *store.Store, o Options) (Report, error) {
	conn, err := st.OpenOptional(contacts.DB)
	if err != nil {
		return Report{}, err
	}
	book := contacts.Book{}
	if conn != nil {
		book, err = contacts.Load(conn, nil)
		conn.Close()
		if err != nil {
			return Report{}, err
		}
	}
	ref, err := resolve.Session(st, o.Session, book, resolve.Options{Activity: true, Jobs: o.Jobs, Loc: o.Env.Loc})
	if err != nil {
		return Report{}, err
	}
	r := Report{Username: ref.Username, DisplayName: book.Display(ref.Username, contacts.PersonalRemark)}
	account := st.AccountUsername()

	// The cache layout does not depend on the messages, so it is found and
	// indexed while they are read.
	sources := make(chan mediaSources, 1)
	go func() { sources <- findMediaSources(o.Env, st.Root, account, ref.Username, o.Jobs) }()

	chat := resolve.Chat{
		Session:     ref,
		DisplayName: r.DisplayName,
		Account:     account,
		Names:       contacts.Names{Book: book, Mode: contacts.PersonalRemark},
		Loc:         o.Env.Loc,
	}
	msgs, err := readMessages(st, chat, o.Jobs)
	if err != nil {
		<-sources
		return Report{}, err
	}
	src := <-sources
	if len(msgs) == 0 {
		return Report{}, fmt.Errorf("No messages found for '%s'", ref.Username)
	}
	r.Messages = len(msgs)
	if err := os.MkdirAll(o.OutputDir, 0o755); err != nil {
		return Report{}, fmt.Errorf("Cannot create output dir: %w", err)
	}
	stageDir, err := os.MkdirTemp(o.OutputDir, ".tg-export-*")
	if err != nil {
		return Report{}, fmt.Errorf("Cannot create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	// Stage chat.txt, chat.csv, chat.json, and media/ inside stageDir first,
	// then commit into OutputDir with rollback if any replacement fails (for
	// instance when chat.csv is locked open in a spreadsheet on Windows) so a
	// previous archive is never left half-overwritten.
	type written struct {
		err error
	}
	done := make(chan written, 1)
	go func() {
		_, err := writeArchive(stageDir, ref.Username, r.DisplayName, msgs)
		done <- written{err}
	}()
	plan := planMedia(msgs, src, ref.Username)
	w := <-done
	if w.err != nil {
		return Report{}, w.err
	}

	stageMediaDir := filepath.Join(stageDir, "media")
	mediaOutcomes := exportMedia(o.Env, src, plan, stageMediaDir, ref.Username, o.Jobs)
	voices, err := exportVoices(o.Env, st, src, ref.Username, stageMediaDir, len(plan.jobs)+1, msgs)
	if err != nil {
		return Report{}, err
	}
	mediaOutcomes = append(mediaOutcomes, voices...)

	finalFiles, err := commitStagedArchive(stageDir, o.OutputDir)
	if err != nil {
		return Report{}, err
	}
	r.Files = finalFiles

	finalMediaDir := filepath.Join(o.OutputDir, "media")
	for i := range mediaOutcomes {
		if mediaOutcomes[i].Path != "" {
			mediaOutcomes[i].Path = filepath.Join(finalMediaDir, filepath.Base(mediaOutcomes[i].Path))
		}
	}
	r.Media = mediaOutcomes
	return r, nil
}

// readMessages reads and decodes every message of the chat, oldest first.
func readMessages(st *store.Store, chat resolve.Chat, jobs int) ([]message, error) {
	rows, err := msgdb.ReadSession(st, chat.Session.Username, jobs, msgdb.SessionOptions{
		ScanOptions: msgdb.ScanOptions{Order: msgdb.Oldest},
	})
	if err != nil {
		return nil, err
	}
	msgs := make([]message, len(rows.Rows))
	var missingRecordLocalIDs []int64
	for i, row := range rows.Rows {
		var localID int64
		if row.HasLocalID {
			localID = row.LocalID
		}
		atts := decode.ExtractAttachments(decode.Raw{
			LocalType: row.LocalType,
			Body:      row.Body,
			Packed:    row.Packed,
		})
		hasForwarded := false
		for _, a := range atts {
			if a.Forwarded {
				hasForwarded = true
				break
			}
		}
		recordDir := decode.ExtractRecordDir(row.Packed)
		if recordDir == "" && localID > 0 && hasForwarded {
			missingRecordLocalIDs = append(missingRecordLocalIDs, localID)
		}
		// The archive shows voice messages without their [voice:id] tag;
		// voice files are named by local id instead.
		row.HasLocalID = false
		m := chat.Decode(row, tgtime.Minutes(1))
		msgs[i] = message{
			Time:        tgtime.FormatLocal(row.CreateTime, chat.Loc),
			Timestamp:   row.CreateTime,
			Sender:      m.Sender,
			Type:        row.LocalType,
			TypeName:    m.Type.Label(),
			Content:     m.Content,
			localID:     localID,
			rawBody:     row.Body,
			packed:      row.Packed,
			recordDir:   recordDir,
			attachments: atts,
		}
	}
	if len(missingRecordLocalIDs) > 0 {
		if fallback := msgdb.LoadResourceRecordDirs(st, chat.Session.Username, missingRecordLocalIDs); len(fallback) > 0 {
			for i := range msgs {
				if msgs[i].recordDir == "" && msgs[i].localID > 0 {
					msgs[i].recordDir = fallback[msgs[i].localID]
				}
			}
		}
	}
	return msgs, nil
}
