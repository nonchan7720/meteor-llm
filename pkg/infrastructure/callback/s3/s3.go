// Package s3 is LiteLLM's s3 / s3_v2 callback (S3Logger): the StandardLoggingPayload of each call
// is uploaded to an S3 bucket as one JSON object, in batches. It is configured by
// litellm_settings.s3_callback_params.
//
// The object key is "{s3_path}/{key alias}/{YYYY-MM-DD}/time-{HH-MM-SS-micros}_{id}.json" (the key
// alias only with s3_use_key_prefix, the hour after the date with s3_partition_granularity: hour),
// from the call's start time.
//
// Not ported: s3_use_team_prefix (teams are not stored; a warning says so), s3_strip_base64_files, s3_log_prompts_only, cold storage, adaptive concurrency, web
// identity tokens and the batch file upload.
package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/batch"
)

// Names are the callback names (s3 is the same logger as s3_v2 here).
var Names = []string{"s3", "s3_v2"}

const (
	maxConcurrentUploads = 16
	cacheControl         = "private, immutable, max-age=31536000, s-maxage=0"
)

// API is the part of the S3 client the callback uses.
type API interface {
	PutObject(ctx context.Context, in *awss3.PutObjectInput, opts ...func(*awss3.Options)) (*awss3.PutObjectOutput, error)
}

type settings struct {
	BucketName            string          `json:"s3_bucket_name"`
	Path                  string          `json:"s3_path"`
	RegionName            string          `json:"s3_region_name"`
	EndpointURL           string          `json:"s3_endpoint_url"`
	AccessKeyID           string          `json:"s3_aws_access_key_id"`
	SecretAccessKey       string          `json:"s3_aws_secret_access_key"`
	SessionToken          string          `json:"s3_aws_session_token"`
	SessionName           string          `json:"s3_aws_session_name"`
	ProfileName           string          `json:"s3_aws_profile_name"`
	RoleName              string          `json:"s3_aws_role_name"`
	UseTeamPrefix         callback.Flag   `json:"s3_use_team_prefix"`
	UseKeyPrefix          callback.Flag   `json:"s3_use_key_prefix"`
	UseVirtualHostedStyle callback.Flag   `json:"s3_use_virtual_hosted_style"`
	PartitionGranularity  string          `json:"s3_partition_granularity"`
	ServerSideEncryption  string          `json:"s3_server_side_encryption"`
	SSEKMSKeyID           string          `json:"s3_sse_kms_key_id"`
	FlushInterval         callback.Number `json:"s3_flush_interval"`
	BatchSize             callback.Number `json:"s3_batch_size"`
	MaxConcurrentUploads  callback.Number `json:"s3_max_concurrent_uploads"`
}

type element struct {
	key      string
	download string
	body     []byte
}

// S3Logger is the s3 callback.
type S3Logger struct {
	cfg         settings
	client      API
	concurrency int
	logger      *slog.Logger
	batch       *batch.Batcher[element]
}

// New builds the callback and its S3 client from the settings.
func New(s callback.Settings, logger *slog.Logger) (*S3Logger, error) {
	cfg, err := decode(s)
	if err != nil {
		return nil, err
	}
	awsCfg, err := awsconfig.FromCredentials(context.Background(), awsconfig.Credentials{
		Region:          cfg.RegionName,
		AccessKeyID:     cfg.AccessKeyID,
		SecretAccessKey: cfg.SecretAccessKey,
		SessionToken:    cfg.SessionToken,
		ProfileName:     cfg.ProfileName,
		RoleName:        cfg.RoleName,
		SessionName:     cfg.SessionName,
	})
	if err != nil {
		return nil, fmt.Errorf("s3: %w", err)
	}
	client := awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		if cfg.EndpointURL != "" {
			o.BaseEndpoint = aws.String(cfg.EndpointURL)
			// a custom endpoint (MinIO, ...) is addressed path-style unless virtual-hosted is asked for
			o.UsePathStyle = !cfg.UseVirtualHostedStyle.Bool()
		}
	})
	return newLogger(cfg, client, logger), nil
}

// NewWithS3 builds the callback with an S3 client.
func NewWithS3(s callback.Settings, client API, logger *slog.Logger) (*S3Logger, error) {
	cfg, err := decode(s)
	if err != nil {
		return nil, err
	}
	return newLogger(cfg, client, logger), nil
}

func decode(s callback.Settings) (settings, error) {
	var cfg settings
	if err := s.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("s3: %w", err)
	}
	if cfg.BucketName == "" {
		return cfg, errors.New("s3: s3_callback_params.s3_bucket_name is required")
	}
	switch cfg.PartitionGranularity {
	case "", "day", "hour":
	default:
		return cfg, fmt.Errorf("s3: s3_partition_granularity must be day or hour, not %q", cfg.PartitionGranularity)
	}
	if cfg.SSEKMSKeyID != "" && cfg.ServerSideEncryption == "" {
		cfg.ServerSideEncryption = string(types.ServerSideEncryptionAwsKms)
	}
	return cfg, nil
}

func newLogger(cfg settings, client API, logger *slog.Logger) *S3Logger {
	if logger == nil {
		logger = slog.Default()
	}
	l := &S3Logger{cfg: cfg, client: client, logger: logger.With("callback", "s3")}
	if cfg.UseTeamPrefix.Bool() {
		l.logger.Warn("s3_use_team_prefix is not supported: the object keys have no team alias, as teams are not stored (keys carry a team id only)")
	}
	l.concurrency = maxConcurrentUploads
	if cfg.MaxConcurrentUploads.Int() > 0 {
		l.concurrency = cfg.MaxConcurrentUploads.Int()
	}
	opts := batch.Options{
		Size:     batch.EnvInt("DEFAULT_S3_BATCH_SIZE", 512),
		Interval: time.Duration(batch.EnvInt("DEFAULT_S3_FLUSH_INTERVAL_SECONDS", 10)) * time.Second,
	}
	if cfg.BatchSize.Int() > 0 {
		opts.Size = cfg.BatchSize.Int()
	}
	if cfg.FlushInterval.Float() > 0 {
		opts.Interval = time.Duration(cfg.FlushInterval.Float() * float64(time.Second))
	}
	l.batch = batch.New(l.upload, opts)
	return l
}

// LogSuccessEvent queues the payload of a successful call.
func (l *S3Logger) LogSuccessEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.add(ctx, ev)
}

// LogFailureEvent queues the payload of a failed call.
func (l *S3Logger) LogFailureEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.add(ctx, ev)
}

// Flush uploads what is queued.
func (l *S3Logger) Flush(ctx context.Context) { l.batch.Flush(ctx) }

// Close uploads what is queued.
func (l *S3Logger) Close(ctx context.Context) error { return l.batch.Close(ctx) }

func (l *S3Logger) add(ctx context.Context, ev *callback.LogEvent) error {
	p := ev.Payload
	if p == nil {
		return errors.New("s3: standard logging payload missing")
	}
	if p.ID == "" {
		return errors.New("s3: the payload id is missing")
	}
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("s3: %w", err)
	}
	start := startTime(p.StartTime)
	var prefixes []string
	if l.cfg.UseKeyPrefix.Bool() && p.Metadata.KeyAlias != "" {
		prefixes = append(prefixes, string(p.Metadata.KeyAlias))
	}
	l.batch.Add(ctx, element{
		key:      ObjectKey(l.cfg.Path, prefixes, start, p.ID, l.cfg.PartitionGranularity == "hour"),
		download: downloadName(start, p.ID),
		body:     body,
	})
	return nil
}

// startTime is the payload's start time (seconds since the epoch) in local time, as LiteLLM's
// start_time datetime is.
func startTime(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(math.Round(frac*1e6))*1e3).Local()
}

func clock(t time.Time) string {
	return fmt.Sprintf("%02d-%02d-%02d-%06d", t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/1e3)
}

// The bounds of an object's names, in bytes (constants.py): of its key and of the key's last part, which
// S3 sets, of the name it downloads as, and of what a longer name keeps ahead of its digest.
const (
	maxKey, maxKeyName, maxDownloadName = 1024, 255, 1024
	boundedHead, minBoundedName         = 64, 64
	prefixDigest                        = 16
)

// ObjectKey is where a payload is stored (get_s3_object_key). The id may be the client's: a name too long
// for S3 is cut and followed by its digest, and so are the prefixes only when that is not enough.
func ObjectKey(path string, prefixes []string, start time.Time, id string, hourly bool) string {
	var sb strings.Builder
	if path != "" {
		sb.WriteString(strings.TrimRight(path, "/") + "/")
	}
	for _, p := range prefixes {
		sb.WriteString(p + "/")
	}
	prefix := sb.String()
	date := start.Format("2006-01-02") + "/"
	if hourly {
		date += fmt.Sprintf("%02d/", start.Hour())
	}
	name := "time-" + clock(start) + "_" + id
	safe := strings.NewReplacer("/", "_", ":", "_").Replace(name)
	const ext = ".json"
	if key := prefix + date + safe + ext; len(key) <= maxKey && len(safe) <= maxKeyName-len(ext) {
		return key
	}
	budget := maxKey - len(date) - len(ext)
	if len(prefix)+minBoundedName <= budget {
		return prefix + date + boundedName(name, safe, min(maxKeyName-len(ext), budget-len(prefix))) + ext
	}
	shortest := boundedName(name, safe, minBoundedName)
	return boundedPrefix(prefix, budget-len(shortest)) + date + shortest + ext
}

// downloadName is the name the object downloads as (get_s3_object_download_filename).
func downloadName(start time.Time, id string) string {
	name := "time-" + start.Format("2006-01-02") + "T" + clock(start) + "_"
	safe := name + strings.NewReplacer("/", "_", `"`, "_").Replace(id)
	const ext = ".json"
	if len(safe) <= maxDownloadName-len(ext) {
		return safe + ext
	}
	return boundedName(name+id, safe, maxDownloadName-len(ext)) + ext
}

// boundedName is as much of name, made safe, as limit allows, then the digest of the whole name.
func boundedName(name, safe string, limit int) string {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
	if head := truncated(safe, min(boundedHead, limit-len(digest)-1)); head != "" {
		return head + "_" + digest
	}
	return digest
}

// boundedPrefix is as much of the prefix as limit allows, then a part with its digest.
func boundedPrefix(prefix string, limit int) string {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(prefix)))[:prefixDigest] + "/"
	if limit < len(digest) {
		return ""
	}
	if head := strings.TrimRight(truncated(prefix, limit-len(digest)-1), "/"); head != "" {
		return head + "/" + digest
	}
	return digest
}

// truncated is s cut to at most limit bytes, between two characters.
func truncated(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// upload puts each object of a batch, a few at a time, and returns those that failed with an error
// a retry can clear (no response, 408, 429 or 5xx); the others are dropped.
func (l *S3Logger) upload(ctx context.Context, items []element) []element {
	var (
		mu    sync.Mutex
		retry []element
		wg    sync.WaitGroup
		sem   = make(chan struct{}, l.concurrency)
	)
	for _, e := range items {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			err := l.put(ctx, e)
			if err == nil {
				return
			}
			transient := isTransient(err)
			l.logger.Error("upload failed", "key", e.key, "error", err, "retry", transient)
			if transient {
				mu.Lock()
				retry = append(retry, e)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return retry
}

func (l *S3Logger) put(ctx context.Context, e element) error {
	in := &awss3.PutObjectInput{
		Bucket:             aws.String(l.cfg.BucketName),
		Key:                aws.String(e.key),
		Body:               bytes.NewReader(e.body),
		ContentType:        aws.String("application/json"),
		ContentLanguage:    aws.String("en"),
		ContentDisposition: aws.String(`inline; filename="` + e.download + `"`),
		CacheControl:       aws.String(cacheControl),
	}
	if l.cfg.ServerSideEncryption != "" {
		in.ServerSideEncryption = types.ServerSideEncryption(l.cfg.ServerSideEncryption)
		if l.cfg.SSEKMSKeyID != "" && strings.HasPrefix(l.cfg.ServerSideEncryption, "aws:kms") {
			in.SSEKMSKeyId = aws.String(l.cfg.SSEKMSKeyID)
		}
	}
	_, err := l.client.PutObject(ctx, in)
	return err
}

func isTransient(err error) bool {
	re, ok := errors.AsType[*awshttp.ResponseError](err)
	if !ok {
		return true
	}
	code := re.HTTPStatusCode()
	return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500
}
