package desk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// CompactionJournal identifies the previous request checkpoint, not a dispatch attempt.
// Once intent exists, absence of a completed checkpoint is ambiguous: never pay again.
type CompactionJournal struct {
	SessionID  string              `json:"session_id"`
	Checkpoint string              `json:"checkpoint"`
	Transcript string              `json:"transcript"`
	Offset     int64               `json:"offset"`
	RunID      string              `json:"run_id"`
	ItemID     string              `json:"item_id"`
	Receipt    *DesignerCompaction `json:"receipt,omitempty"`
}

func DesignerCompactionFile(laneRoot, session, checkpoint string) string {
	return filepath.Join(laneRoot, "compactions", session, checkpoint+".json")
}

func WriteCompactionJournal(path string, j CompactionJournal, exclusive bool) error {
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	name := path
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if !exclusive {
		name = path + ".next"
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(name, flags, 0644)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !exclusive {
		return os.Rename(name, path)
	}
	return nil
}

func RecoverCompaction(j *CompactionJournal) error {
	f, err := os.Open(j.Transcript)
	if err != nil {
		return fmt.Errorf("ambiguous compaction completion: %w", err)
	}
	defer f.Close()
	if _, err = f.Seek(j.Offset, io.SeekStart); err != nil {
		return err
	}
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64<<10), 16<<20)
	count := 0
	for scan.Scan() {
		var e struct {
			Type              string `json:"type"`
			TokensBefore      *int   `json:"tokensBefore"`
			ContextTokenFacts struct {
				After struct {
					Tokens *int `json:"tokens"`
				} `json:"after"`
			} `json:"contextTokenFacts"`
			Usage struct {
				TotalTokens *int64 `json:"totalTokens"`
				Cost        struct {
					Total *float64 `json:"total"`
				} `json:"cost"`
			} `json:"usage"`
		}
		if json.Unmarshal(scan.Bytes(), &e) != nil || e.Type != "compaction" {
			continue
		}
		count++
		if e.TokensBefore != nil && e.ContextTokenFacts.After.Tokens != nil {
			j.Receipt = &DesignerCompaction{TokensBefore: e.TokensBefore, TokensAfter: e.ContextTokenFacts.After.Tokens, Tokens: e.Usage.TotalTokens, CostUSD: e.Usage.Cost.Total}
		}
	}
	if err = scan.Err(); err != nil {
		return err
	}
	if count != 1 || j.Receipt == nil {
		return fmt.Errorf("ambiguous compaction completion for session %s at %s: transcript has %d completed checkpoints with no unique receipt; refusing another paid compaction", j.SessionID, j.Checkpoint, count)
	}
	return nil
}
