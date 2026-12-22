package video

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/redis/go-redis/v9"
)

// storage.go selects private disk or shared S3 storage for temporary video.
// Every upload passes a local container check before publication. Shared
// deployments require dedicated credentials and a bucket independent from
// backups. Only server-generated identifiers become filesystem or object keys.
//
// Redis owns admission and expiry. A node opens the configured store lazily
// so a missing video dependency leaves unrelated gateway traffic available.
// The collector keeps working after uploads stop and can recover pending
// removals from the shared index after another node exits.

// The server opens a single metadata pool and shares processing slots across requests.
var configured = sync.OnceValues(openStore)

// bucket stores only Astra video objects in a private S3 namespace.
type bucket struct {
	client *s3.Client // dedicated object client
	name   string     // private bucket name
}

// NewLocalStore binds a private staging directory to a metadata client.
// Callers own the client and schedule Sweep for their node. The directory
// must exist and have owner-only access before accepting uploaded media.
func NewLocalStore(dir string, db *redis.Client) *Store {
	return &Store{db: db, dir: dir, slots: make(chan struct{}, 2), now: time.Now}
}

// Current returns the node store when configured. Callers check Enabled
// separately because disabling new work must still allow cleanup and deletion.
func Current() (*Store, error) { return configured() }

// Enabled reports whether new video uploads and inferences are permitted.
func Enabled() bool { return os.Getenv("ASTRA_VIDEO_ENABLED") == "true" }

// openStore creates the private staging directory and initializes dedicated
// metadata and object clients. Shared mode requires all S3 settings. The
// background collector runs for the process lifetime and retries each minute.
func openStore() (*Store, error) {
	opt, err := redis.ParseURL(os.Getenv("ASTRA_VIDEO_REDIS_URL"))
	if err != nil {
		return nil, ErrCapacity
	}
	dir := os.Getenv("ASTRA_VIDEO_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "tokenrouter-astra-video")
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return nil, ErrCapacity
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, ErrCapacity
	}
	s := NewLocalStore(dir, nil)
	switch os.Getenv("ASTRA_VIDEO_STORAGE") {
	case "local":
	case "s3":
		name, endpoint := os.Getenv("ASTRA_VIDEO_BUCKET"), os.Getenv("ASTRA_VIDEO_ENDPOINT")
		key, secret := os.Getenv("ASTRA_VIDEO_ACCESS_KEY"), os.Getenv("ASTRA_VIDEO_SECRET_KEY")
		region := os.Getenv("ASTRA_VIDEO_REGION")
		if name == "" || key == "" || secret == "" || region == "" || !strings.HasPrefix(endpoint, "https://") {
			return nil, ErrCapacity
		}
		s.objects = &bucket{name: name, client: s3.New(s3.Options{
			Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
			Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""),
		})}
	default:
		return nil, ErrCapacity
	}
	s.db = redis.NewClient(opt)
	// No Redis expiration events are required. Repeat scans even after an
	// unsuccessful pass so unavailable objects continue to count against capacity.
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = s.Sweep(ctx)
			cancel()
			time.Sleep(time.Minute)
		}
	}()
	return s, nil
}

// validMP4 requires an MP4 file type and a decodable video stream.
// The probe accepts only local files, has a fixed time budget and never
// receives a client-supplied path or URL.
func validMP4(ctx context.Context, path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	var header [12]byte
	if _, err = io.ReadFull(file, header[:]); err != nil || string(header[4:8]) != "ftyp" || binary.BigEndian.Uint32(header[:4]) < 16 {
		return false
	}
	brand := string(header[8:])
	if !strings.HasPrefix(brand, "iso") && brand != "mp41" && brand != "mp42" && brand != "avc1" && brand != "M4V " {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-select_streams", "V:0", "-show_entries", "stream=codec_type", "-of", "csv=p=0", path).Output()
	return err == nil && bytes.Equal(bytes.TrimSpace(result), []byte("video"))
}

// put streams the bounded staging file into the shared private prefix.
func (b *bucket) put(ctx context.Context, id, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = b.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &b.name, Key: aws.String("astra/" + id), Body: f, ContentType: aws.String("video/mp4")})
	return err
}

// open returns a streaming response owned by the calling lease. The caller
// closes the body before releasing its lease, including on cancellation or
// upstream rejection.
func (b *bucket) open(ctx context.Context, id string) (io.ReadCloser, error) {
	out, err := b.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &b.name, Key: aws.String("astra/" + id)})
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}

// remove requests idempotent deletion before Redis returns storage capacity.
func (b *bucket) remove(ctx context.Context, id string) error {
	_, err := b.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.name, Key: aws.String("astra/" + id)})
	return err
}
