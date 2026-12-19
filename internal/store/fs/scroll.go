package fs

import (
	"bytes"
	"hash/fnv"
	"strings"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

// Scrollback is stored as content-defined chunks: lines are cut into chunks at lines whose
// hash hits a boundary pattern, so when the scrollback scrolls by a few lines most chunks are
// byte-identical to the previous capture and are not written again (§5 rule 2).

const (
	chunkMinLines = 32
	chunkMaxLines = 512
	chunkMask     = 63 // ~1 boundary per 64 lines on average
)

// SplitChunks cuts text (newline-separated lines) into content-defined chunks.
func SplitChunks(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	var chunks []string
	var cur strings.Builder
	n := 0
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		cur.WriteString(ln)
		n++
		h := fnv.New32a()
		_, _ = h.Write([]byte(ln))
		if (n >= chunkMinLines && h.Sum32()&chunkMask == 0) || n >= chunkMaxLines {
			chunks = append(chunks, cur.String())
			cur.Reset()
			n = 0
		}
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

// PutScroll stores text and returns its reference plus the bytes newly written.
func PutScroll(dir, text, sig string) (*model.Scroll, int, error) {
	ref := &model.Scroll{Sig: sig, Lines: strings.Count(text, "\n")}
	written := 0
	for _, c := range SplitChunks(text) {
		h, wrote, err := PutBlob(dir, []byte(c))
		if err != nil {
			return nil, written, err
		}
		if wrote {
			written += len(c)
		}
		ref.Chunks = append(ref.Chunks, h)
	}
	return ref, written, nil
}

// GetScroll reassembles scrollback text. Missing chunks are skipped (fail soft).
func GetScroll(dir string, ref *model.Scroll) (string, bool) {
	if ref == nil {
		return "", true
	}
	var b bytes.Buffer
	ok := true
	for _, h := range ref.Chunks {
		data, err := GetBlob(dir, h)
		if err != nil {
			ok = false
			continue
		}
		b.Write(data)
	}
	return b.String(), ok
}
