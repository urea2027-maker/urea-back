// Package s3photos stores photos in a private S3 bucket. Clients upload straight to S3 with a signed
// URL and read with another short-lived signed URL, so the bucket is never public and the API never
// carries the image bytes.
//
// A photo reference is s3://<bucket>/<company>/<yyyymm>/<uuid>.<ext>. The company is part of the key
// and is checked on every reference the API accepts, so one company cannot attach another company's
// photo to its orders.
package s3photos

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/service"
)

const (
	UploadTTL = 5 * time.Minute
	ViewTTL   = time.Hour
)

var extensions = map[api.UploadRequestContentType]string{
	api.UploadRequestContentTypeImagejpeg: "jpg",
	api.UploadRequestContentTypeImagepng:  "png",
	api.UploadRequestContentTypeImagewebp: "webp",
	api.UploadRequestContentTypeImageheic: "heic",
}

// MaxBytes is the largest photo accepted (the contract says 10 MB).
const MaxBytes = 10 << 20

// MaxAvatarBytes is the avatar-specific upload cap.
const MaxAvatarBytes = 5 << 20

var keyPattern = regexp.MustCompile(`^([a-z0-9-]{1,40})/[0-9]{6}/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(jpg|png|webp|heic)$`)

type Photos struct {
	bucket  string
	presign *s3.PresignClient
	now     func() time.Time
	newID   func() string
}

var _ service.Photos = (*Photos)(nil)

func New(bucket string, client *s3.Client) *Photos {
	return &Photos{bucket: bucket, presign: s3.NewPresignClient(client), now: time.Now, newID: uuid.NewString}
}

func (p *Photos) NewUpload(ctx context.Context, companyID string, ct api.UploadRequestContentType, size int, purpose *api.UploadRequestPurpose) (api.Upload, error) {
	ext, ok := extensions[ct]
	if !ok || size < 1 || size > MaxBytes {
		return api.Upload{}, errors.New("s3photos: unsupported content type or size")
	}
	if purpose != nil {
		switch *purpose {
		case api.UploadRequestPurposeAvatar:
			if (ct != api.UploadRequestContentTypeImagejpeg && ct != api.UploadRequestContentTypeImagepng) || size > MaxAvatarBytes {
				return api.Upload{}, errors.New("s3photos: avatars must be JPEG or PNG up to 5 MiB")
			}
		case api.UploadRequestPurposeOrder:
		default:
			return api.Upload{}, errors.New("s3photos: unsupported upload purpose")
		}
	}
	now := p.now().UTC()
	key := fmt.Sprintf("%s/%s/%s.%s", companyID, now.Format("200601"), p.newID(), ext)
	// Content-Type and Content-Length are signed, so S3 refuses a file of another type or size.
	req, err := p.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(p.bucket), Key: aws.String(key), ContentType: aws.String(string(ct)),
		ContentLength: aws.Int64(int64(size)),
	}, s3.WithPresignExpires(UploadTTL))
	if err != nil {
		return api.Upload{}, fmt.Errorf("s3photos: signing upload: %w", err)
	}
	return api.Upload{UploadUrl: req.URL, PhotoRef: "s3://" + p.bucket + "/" + key, ExpiresAt: now.Add(UploadTTL)}, nil
}

// key extracts the object key from a reference, or fails if it is not one of ours.
func (p *Photos) key(ref string) (company, key string, err error) {
	key, ok := strings.CutPrefix(ref, "s3://"+p.bucket+"/")
	if !ok {
		return "", "", errors.New("not a reference of this bucket")
	}
	m := keyPattern.FindStringSubmatch(key)
	if m == nil {
		return "", "", errors.New("malformed reference")
	}
	return m[1], key, nil
}

func (p *Photos) Validate(companyID, ref string) error {
	company, _, err := p.key(ref)
	if err != nil {
		return err
	}
	if company != companyID {
		return errors.New("the photo belongs to another company")
	}
	return nil
}

func (p *Photos) URL(ctx context.Context, ref string) (string, error) {
	_, key, err := p.key(ref)
	if err != nil {
		return "", err
	}
	req, err := p.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(p.bucket), Key: aws.String(key)},
		s3.WithPresignExpires(ViewTTL))
	if err != nil {
		return "", fmt.Errorf("s3photos: signing view: %w", err)
	}
	return req.URL, nil
}
