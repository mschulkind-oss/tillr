package event

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// PayloadBlobsDDL is the content-addressed payload table (design section 4.3). Rows are
// written only by AppendWithThreshold for blob-eligible kinds, and only the Tier-1 compactor
// deletes them.
const PayloadBlobsDDL = `
CREATE TABLE IF NOT EXISTS payload_blobs (
  sha256     TEXT PRIMARY KEY,
  codec      TEXT NOT NULL,
  raw_bytes  INTEGER NOT NULL,
  body       BLOB NOT NULL,
  created_at INTEGER NOT NULL
);
`

// PayloadBlobIndexDDL is the partial digest index, applied after events.payload_sha256 exists.
const PayloadBlobIndexDDL = `
CREATE INDEX IF NOT EXISTS idx_events_payload_sha256
  ON events(payload_sha256) WHERE payload_sha256 IS NOT NULL;
`

// DefaultPayloadCompressThresholdBytes is the canonical size at or above which an
// eligible payload is offloaded to payload_blobs.
const DefaultPayloadCompressThresholdBytes int64 = 1024

const (
	codecRaw  = "raw"
	codecZstd = "zstd"
)

var (
	blobEligibleMu sync.RWMutex
	blobEligible   = map[string]bool{}
)

// RegisterBlobEligible opts one registered event kind into blob offloading. It is idempotent
// for the same kind; an empty or unregistered kind is refused.
func RegisterBlobEligible(kind string) error {
	if kind == "" {
		return fmt.Errorf("event: a blob-eligible kind needs a name")
	}
	if _, err := Lookup(kind); err != nil {
		return fmt.Errorf("event: blob-eligible kind %q: %w", kind, err)
	}
	blobEligibleMu.Lock()
	defer blobEligibleMu.Unlock()
	blobEligible[kind] = true
	return nil
}

// IsBlobEligible reports whether kind was registered with RegisterBlobEligible. The default
// is false: no kind is offloaded until it is explicitly enrolled.
func IsBlobEligible(kind string) bool {
	blobEligibleMu.RLock()
	defer blobEligibleMu.RUnlock()
	return blobEligible[kind]
}

// CanonicalizePayload returns deterministic compact JSON: object keys sorted, and numbers
// kept as their exact source tokens so integers above 2^53 do not pass through float64.
func CanonicalizePayload(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("event: canonicalizing payload: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("event: canonicalizing payload: trailing data")
	}
	return json.Marshal(v)
}

var (
	zstdEncoderOnce sync.Once
	zstdEncoder     *zstd.Encoder
	zstdEncoderErr  error
	zstdDecoderOnce sync.Once
	zstdDecoder     *zstd.Decoder
	zstdDecoderErr  error
)

func encodeZstd(data []byte) ([]byte, error) {
	zstdEncoderOnce.Do(func() {
		zstdEncoder, zstdEncoderErr = zstd.NewWriter(nil)
	})
	if zstdEncoderErr != nil {
		return nil, fmt.Errorf("event: zstd encoder: %w", zstdEncoderErr)
	}
	return zstdEncoder.EncodeAll(data, nil), nil
}

func decodeZstd(body []byte) ([]byte, error) {
	zstdDecoderOnce.Do(func() {
		zstdDecoder, zstdDecoderErr = zstd.NewReader(nil)
	})
	if zstdDecoderErr != nil {
		return nil, fmt.Errorf("event: zstd decoder: %w", zstdDecoderErr)
	}
	return zstdDecoder.DecodeAll(body, nil)
}

// AppendWithThreshold is Append with the blob threshold made explicit. An eligible kind whose
// canonical payload is at least thresholdBytes (and thresholdBytes > 0) is stored in
// payload_blobs and the event row keeps the inline placeholder '{}' with a non-NULL digest.
// Everything else is stored inline exactly as Append stores it.
func AppendWithThreshold(ctx context.Context, tx *sql.Tx, e Event, thresholdBytes int64) (int64, error) {
	if _, err := Lookup(e.Kind); err != nil {
		return 0, err
	}
	payload := "{}"
	raw := []byte(payload)
	if e.Payload != nil {
		encoded, err := json.Marshal(e.Payload)
		if err != nil {
			return 0, fmt.Errorf("event: encoding payload: %w", err)
		}
		payload = string(encoded)
		raw = encoded
	}
	var sha any
	if thresholdBytes > 0 && IsBlobEligible(e.Kind) {
		canonical, err := CanonicalizePayload(raw)
		if err != nil {
			return 0, err
		}
		if int64(len(canonical)) >= thresholdBytes {
			digest, err := putBlob(ctx, tx, canonical, e.At.UnixMilli())
			if err != nil {
				return 0, fmt.Errorf("event: storing payload blob for %q: %w", e.Kind, err)
			}
			sha = digest
			payload = "{}"
		}
	}
	var objectType any
	if e.ObjectType != "" {
		objectType = e.ObjectType
	}
	result, err := tx.ExecContext(ctx,
		`INSERT INTO events (ts, kind, object_type, object_id, revision, payload, payload_sha256)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.At.UnixMilli(), e.Kind, objectType, nullString(e.ObjectID), nullInt(e.Revision), payload, sha,
	)
	if err != nil {
		return 0, fmt.Errorf("event: appending %q: %w", e.Kind, err)
	}
	return result.LastInsertId()
}

// putBlob stores canonical bytes under their SHA-256 and returns the digest. zstd is chosen
// only when strictly smaller than the raw bytes; identical canonical bytes deduplicate.
func putBlob(ctx context.Context, tx *sql.Tx, canonical []byte, createdMs int64) (string, error) {
	sum := sha256.Sum256(canonical)
	digest := hex.EncodeToString(sum[:])
	codec, body := codecRaw, canonical
	if z, err := encodeZstd(canonical); err != nil {
		return "", err
	} else if len(z) < len(canonical) {
		codec, body = codecZstd, z
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO payload_blobs (sha256, codec, raw_bytes, body, created_at) VALUES (?, ?, ?, ?, ?)`,
		digest, codec, len(canonical), body, createdMs,
	); err != nil {
		return "", err
	}
	return digest, nil
}

// ResolvePayload returns the event's payload. Inline rows return their text unchanged. A
// blob-backed row is decoded and verified; a missing blob, an unknown codec, a bad zstd
// stream, a length mismatch or a digest mismatch fails with an error naming the sequence and
// the SHA-256.
func ResolvePayload(seq int64, inline string, sha sql.NullString, codec sql.NullString, rawBytes sql.NullInt64, body []byte) (json.RawMessage, error) {
	if !sha.Valid {
		return json.RawMessage(inline), nil
	}
	digest := sha.String
	if !codec.Valid {
		return nil, fmt.Errorf("event %d: payload blob %s is missing", seq, digest)
	}
	var data []byte
	switch codec.String {
	case codecRaw:
		data = body
	case codecZstd:
		d, err := decodeZstd(body)
		if err != nil {
			return nil, fmt.Errorf("event %d: payload blob %s has a corrupt zstd stream: %w", seq, digest, err)
		}
		data = d
	default:
		return nil, fmt.Errorf("event %d: payload blob %s has unknown codec %q", seq, digest, codec.String)
	}
	if !rawBytes.Valid || int64(len(data)) != rawBytes.Int64 {
		return nil, fmt.Errorf("event %d: payload blob %s decodes to %d bytes, want %d", seq, digest, len(data), rawBytes.Int64)
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), digest) {
		return nil, fmt.Errorf("event %d: payload blob %s fails its SHA-256 check", seq, digest)
	}
	return json.RawMessage(append([]byte(nil), data...)), nil
}
