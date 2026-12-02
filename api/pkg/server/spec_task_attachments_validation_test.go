package server

import (
	"testing"

	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
)

func TestSanitiseAttachmentFilename(t *testing.T) {
	cases := []struct {
		name, in, out string
	}{
		{"basic", "screenshot.png", "screenshot.png"},
		{"strips parent dir", "/etc/passwd", "passwd"},
		{"strips relative", "../../../../etc/shadow", "shadow"},
		{"trims whitespace", "  notes.md  ", "notes.md"},
		{"hidden file rejected", ".env", ""},
		{"empty rejected", "", ""},
		{"current dir rejected", ".", ""},
		{"parent dir rejected", "..", ""},
		{"backslash rejected", "a\\b.png", ""},
		{"null byte rejected", "a\x00b.png", ""},
		{"newline rejected", "a.png\n100644 blob 0000000000000000000000000000000000000000\tevil", ""},
		{"tab rejected", "a\tb.png", ""},
		{"escape rejected", "a\x1bb.png", ""},
		{"DEL rejected", "a\x7fb.png", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.out, sanitiseAttachmentFilename(tc.in))
		})
	}
}

func TestDetectAttachmentMime_ExtensionWins(t *testing.T) {
	// Markdown — sniffer returns text/plain, extension upgrades to text/markdown.
	assert.Equal(t, "text/markdown", detectAttachmentMime("notes.md", []byte("# hello")))
	// SVG — sniffer returns text/xml, extension fixes to image/svg+xml.
	assert.Equal(t, "image/svg+xml", detectAttachmentMime("logo.svg", []byte("<svg></svg>")))
	// CSV — sniffer returns text/plain, extension fixes to text/csv.
	assert.Equal(t, "text/csv", detectAttachmentMime("data.csv", []byte("a,b\n1,2\n")))
}

func TestDetectAttachmentMime_SnifferWinsWhenExtUnknown(t *testing.T) {
	// PNG magic bytes.
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0}
	assert.Equal(t, "image/png", detectAttachmentMime("screenshot", png))
	// PDF magic bytes.
	pdf := append([]byte("%PDF-1.4\n"), make([]byte, 64)...)
	assert.Equal(t, "application/pdf", detectAttachmentMime("doc", pdf))
}

func TestSvgContainsScript(t *testing.T) {
	clean := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`)
	bad := []byte(`<svg><script>alert(1)</script></svg>`)
	assert.False(t, svgContainsScript(clean))
	assert.True(t, svgContainsScript(bad))
	// Case-insensitive
	assert.True(t, svgContainsScript([]byte(`<SVG><SCRIPT/></SVG>`)))
}

func TestSpecTaskAttachmentUploadsStayOpenWhileAgentIsWorking(t *testing.T) {
	for _, status := range []types.SpecTaskStatus{
		types.TaskStatusBacklog,
		types.TaskStatusQueuedSpecGeneration,
		types.TaskStatusSpecGeneration,
		types.TaskStatusSpecReview,
		types.TaskStatusSpecRevision,
		types.TaskStatusSpecApproved,
		types.TaskStatusImplementationQueued,
		types.TaskStatusImplementation,
		types.TaskStatusImplementationReview,
		types.TaskStatusImplementationFailed,
	} {
		assert.False(t, specTaskAttachmentUploadsLocked(status), "expected uploads unlocked for %s", status)
	}
	for _, status := range []types.SpecTaskStatus{
		types.TaskStatusPreparing,
		types.TaskStatusPullRequest,
		types.TaskStatusDone,
	} {
		assert.True(t, specTaskAttachmentUploadsLocked(status), "expected uploads locked for %s", status)
	}
	assert.True(t, specTaskAttachmentDeletesLocked(types.TaskStatusImplementation))
}

func TestSpecTaskAttachmentLimits(t *testing.T) {
	// Guards the intended per-file limit (100 MB). The upload handler and
	// frontend both derive their enforcement/copy from this constant, so this
	// catches an accidental regression to the old 10 MB.
	assert.Equal(t, 100*1024*1024, types.SpecTaskAttachmentMaxBytes)
	assert.Equal(t, 100*1024*1024, types.SpecTaskInlineAttachmentsMaxBytes)
}

func TestAnyAttachmentTypeIsAccepted(t *testing.T) {
	docx := "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	// A .docx is a zip container: the sniff says application/zip, the extension wins.
	zipHeader := []byte("PK\x03\x04\x14\x00\x06\x00")
	assert.Equal(t, docx, detectAttachmentMime("Processes.docx", zipHeader))
	assert.Equal(t, "application/zip", detectAttachmentMime("bundle.zip", zipHeader))
	assert.Equal(t, "application/octet-stream", detectAttachmentMime("blob.unknownext", []byte{0x00, 0x01, 0x02}))
	assert.Equal(t, "application/octet-stream", detectAttachmentMime("empty.unknownext", nil))
	// Content sniffing still wins over a misleading extension.
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}
	assert.Equal(t, "image/png", detectAttachmentMime("picture.docx", png))
}
