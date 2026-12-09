package s3photos

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/urea2027-maker/urea-back/internal/api"
)

func newPhotos() *Photos {
	client := s3.New(s3.Options{
		Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""),
	})
	p := New("urea-photos", client)
	p.now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	p.newID = func() string { return "3f2b8c1e-1111-4222-8333-444455556666" }
	return p
}

func TestNewUploadSignsTypeAndSize(t *testing.T) {
	p := newPhotos()
	up, err := p.NewUpload(context.Background(), "white-martins", api.UploadRequestContentTypeImagejpeg, 12345, nil)
	if err != nil {
		t.Fatal(err)
	}
	if up.PhotoRef != "s3://urea-photos/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg" {
		t.Fatalf("ref %s", up.PhotoRef)
	}
	u, err := url.Parse(up.UploadUrl)
	if err != nil {
		t.Fatal(err)
	}
	signed := strings.Split(u.Query().Get("X-Amz-SignedHeaders"), ";")
	has := func(h string) bool {
		for _, s := range signed {
			if s == h {
				return true
			}
		}
		return false
	}
	// If these were not signed, a client could upload any type or size with the URL.
	if !has("content-type") || !has("content-length") {
		t.Fatalf("signed headers: %v", signed)
	}
	if u.Query().Get("X-Amz-Expires") != "300" {
		t.Fatalf("expires: %s", u.Query().Get("X-Amz-Expires"))
	}
	if !up.ExpiresAt.Equal(time.Date(2026, 12, 1, 12, 5, 0, 0, time.UTC)) {
		t.Fatalf("expiresAt %v", up.ExpiresAt)
	}
}

func TestNewUploadRejects(t *testing.T) {
	p := newPhotos()
	ctx := context.Background()
	if _, err := p.NewUpload(ctx, "c", "application/pdf", 10, nil); err == nil {
		t.Error("pdf accepted")
	}
	for _, size := range []int{0, -1, MaxBytes + 1} {
		if _, err := p.NewUpload(ctx, "c", api.UploadRequestContentTypeImagepng, size, nil); err == nil {
			t.Errorf("size %d accepted", size)
		}
	}
	avatar := api.UploadRequestPurposeAvatar
	for _, test := range []struct {
		contentType api.UploadRequestContentType
		size        int
	}{
		{api.UploadRequestContentTypeImagejpeg, 5 << 20},
		{api.UploadRequestContentTypeImagewebp, 100},
		{api.UploadRequestContentTypeImagepng, (5 << 20) + 1},
	} {
		_, err := p.NewUpload(ctx, "c", test.contentType, test.size, &avatar)
		if (test.contentType == api.UploadRequestContentTypeImagejpeg && test.size == 5<<20) != (err == nil) {
			t.Errorf("avatar upload %q / %d bytes returned %v", test.contentType, test.size, err)
		}
	}
}

func TestValidate(t *testing.T) {
	p := newPhotos()
	ok := "s3://urea-photos/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg"
	if err := p.Validate("white-martins", ok); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"other company":  ok,
		"other bucket":   "s3://evil/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg",
		"http url":       "https://urea-photos.s3.amazonaws.com/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg",
		"data url":       "data:image/png;base64,AAAA",
		"traversal":      "s3://urea-photos/white-martins/../other/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg",
		"bad extension":  "s3://urea-photos/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.exe",
		"not a uuid":     "s3://urea-photos/white-martins/202612/photo.jpg",
		"empty":          "",
		"extra segments": "s3://urea-photos/white-martins/202612/x/3f2b8c1e-1111-4222-8333-444455556666.jpg",
		"query string":   ok + "?x=1",
		"trailing space": ok + " ",
	}
	for name, ref := range bad {
		company := "white-martins"
		if name == "other company" {
			company = "other"
		}
		if err := p.Validate(company, ref); err == nil {
			t.Errorf("%s: accepted %q", name, ref)
		}
	}
}

func TestURL(t *testing.T) {
	p := newPhotos()
	ref := "s3://urea-photos/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg"
	got, err := p.URL(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	if u.Scheme != "https" || !strings.HasSuffix(u.Path, "/white-martins/202612/3f2b8c1e-1111-4222-8333-444455556666.jpg") ||
		u.Query().Get("X-Amz-Expires") != "3600" {
		t.Fatalf("%s", got)
	}
	if _, err := p.URL(context.Background(), "s3://urea-photos/other-thing.jpg"); err == nil {
		t.Fatal("a malformed reference was signed")
	}
	_ = aws.String // keep the import used if the signing helpers change
}
