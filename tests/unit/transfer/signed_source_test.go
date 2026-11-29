package transfer_test

import (
	"errors"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

func TestSignedResourceIdentity(t *testing.T) {
	const s3 = "https://storage.example/file?X-Amz-Signature="
	const azure = "https://storage.example/file?sv=2018-11-09&sr=b&sig="
	const github = "https://release-assets.githubusercontent.com/file?sv=2018-11-09&sr=b&sig="
	const gcs = "https://storage.example/file?X-Goog-Signature="
	for _, c := range []struct {
		name, first, next string
		match             bool
	}{
		{"s3", s3 + "a&X-Amz-Date=1&versionId=3", s3 + "b&versionId=3&X-Amz-Date=2&X-Amz-Security-Token=new", true},
		{"google", gcs + "a&X-Goog-Credential=old&X-Goog-Expires=15", gcs + "b&X-Goog-Credential=new&X-Goog-Expires=30", true},
		{"azure", azure + "a&st=1&se=2&snapshot=s", azure + "b&st=2&se=3&snapshot=s", true},
		{"github", github + "a&jwt=old&skt=1&ske=2&rsct=zip", github + "b&jwt=new&skt=2&ske=3&rsct=zip", true},
		{"other-host-jwt", azure + "a&jwt=old", azure + "b&jwt=new", false},
		{"different-host", s3 + "a", "https://other.example/file?X-Amz-Signature=b", false},
		{"different-port", s3 + "a", "https://storage.example:8443/file?X-Amz-Signature=b", false},
		{"different-scheme", s3 + "a", "http://storage.example/file?X-Amz-Signature=b", false},
		{"encoded-path", "https://s.example/a%2Fb?X-Amz-Signature=a", "https://s.example/a/b?X-Amz-Signature=b", false},
		{"version", s3 + "a&versionId=1", s3 + "b&versionId=2", false},
		{"repeated-content-params", s3 + "a&item=1&item=2", s3 + "b&item=2&item=1", false},
		{"encoded-content", s3 + "a&item=%2B", s3 + "b&item=+", false},
		{"unknown-amz-field", s3 + "a&X-Amz-Custom=1", s3 + "b&X-Amz-Custom=2", false},
		{"different-family", s3 + "a", gcs + "b", false},
		{"unsigned", "https://storage.example/file", s3 + "a", false},
		{"generic-sig", "https://storage.example/file?sig=1", "https://storage.example/file?sig=2", false},
		{"empty-signature", s3, s3 + "b", false},
		{"ambiguous-signature", s3 + "a&X-Amz-Signature=b", s3 + "c", false},
		{"ambiguous-empty-field", s3 + "a&", s3 + "b", false},
		{"azure-response-type", azure + "a&rsct=zip", azure + "b&rsct=text", false},
		{"google-generation", gcs + "a&generation=1", gcs + "b&generation=2", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := domain.SourceVersion{Resource: c.first, ETag: `"v1"`, Length: 1500}
			next := v
			next.Resource = c.next
			err := v.CheckResume(next)
			if c.match && err != nil || !c.match && !errors.Is(err, domain.ErrorCode(domain.SourceChanged)) {
				t.Fatalf("match %t, result %v", c.match, err)
			}
		})
	}
}

func TestReopenSignedCheckpointUsesConfirmedFileLength(t *testing.T) {
	const original = "https://storage.example/file?X-Amz-Signature=first"
	for _, c := range []struct {
		name, pinned string
		confirmed    bool
		total        int64
		accept       bool
	}{
		{"old-confirmed-record", original, true, 100, true},
		{"old-record-without-total", original, true, 0, false},
		{"old-record-with-only-head", original, false, 100, false},
		{"old-record-without-final-url", "", true, 100, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := domain.Record{
				ID: "saved", URL: original, Directory: t.TempDir(), Name: "file", Status: domain.Paused,
				Completed: 40, Total: c.total, SourceConfirmed: c.confirmed,
				Version: domain.SourceVersion{Resource: c.pinned, ETag: `"v1"`},
			}
			f := &fakeEngine{}
			service(t, f, &fakeRepo{state: application.State{Tasks: []domain.Record{record}}})
			actual := domain.SourceVersion{Resource: "https://storage.example/file?X-Amz-Signature=second", ETag: `"v1"`, Length: 100}
			err := f.enqueued[0].ConfirmSource(t.Context(), actual)
			if c.accept && err != nil || !c.accept && !errors.Is(err, domain.ErrorCode(domain.CheckpointUnverified)) {
				t.Fatalf("expected accept %t, got %v", c.accept, err)
			}
		})
	}
}

func TestSignedResourceRequiresVersionEvidence(t *testing.T) {
	const base = "https://storage.example/file?X-Amz-Signature="
	const tag = `"v1"`
	for _, c := range []struct {
		name, oldTag, newTag string
		oldLength, newLength int64
		failure              string
	}{
		{"same-version", tag, tag, 100, 100, ""},
		{"missing-original-tag", "", tag, 100, 100, domain.CheckpointUnverified},
		{"missing-current-tag", tag, "", 100, 100, domain.CheckpointUnverified},
		{"only-last-modified", "", "", 100, 100, domain.CheckpointUnverified},
		{"weak", `W/"v1"`, `W/"v1"`, 100, 100, domain.CheckpointUnverified},
		{"missing-original-length", tag, tag, 0, 100, domain.CheckpointUnverified},
		{"missing-current-length", tag, tag, 100, 0, domain.CheckpointUnverified},
		{"different-length", tag, tag, 100, 99, domain.SourceChanged},
		{"different-tag", tag, `"v2"`, 100, 100, domain.SourceChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := domain.SourceVersion{Resource: base + "a", ETag: c.oldTag, Length: c.oldLength, LastModified: "Mon, 01 Jan 2024 00:00:00 GMT"}
			next := domain.SourceVersion{Resource: base + "b", ETag: c.newTag, Length: c.newLength, LastModified: old.LastModified}
			err := old.CheckResume(next)
			if c.failure == "" && err != nil || c.failure != "" && !errors.Is(err, domain.ErrorCode(c.failure)) {
				t.Fatalf("expected %q, got %v", c.failure, err)
			}
		})
	}
}
