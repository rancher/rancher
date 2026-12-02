package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	v1 "github.com/rancher/rancher/pkg/apis/catalog.cattle.io/v1"
	"github.com/rancher/rancher/pkg/settings"
	"github.com/rancher/rancher/pkg/utils"
	"github.com/sirupsen/logrus"
)

type bundleValidator struct {
	Endpoint string
	FinalURL string
	ETag     string
}

func pluginDownloadClient() http.Client {
	return http.Client{Timeout: settings.UIPluginDownloadTimeout.GetDuration()}
}

func downloadURL(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "<invalid URL>"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func downloadRequestError(endpoint string, err error) error {
	// The outer URL error includes the request URL, potentially with credentials.
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("get request failed for URL [%s]: %w", downloadURL(endpoint), err)
}

func downloadStatusError(endpoint string, code int) error {
	return fmt.Errorf("failed to fetch URL [%s]: HTTP %d %s", downloadURL(endpoint), code, http.StatusText(code))
}

func pluginStagingDir(plugin *v1.UIPluginEntry) (string, error) {
	// Keep partial bundles outside the directory exposed by the file server.
	return utils.SecureJoin(FSCacheRootDir+"-downloads", filepath.Join(plugin.Name, plugin.Version))
}

func createPluginStagingDir(plugin *v1.UIPluginEntry) (string, error) {
	dir, err := pluginStagingDir(plugin)
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0700)
}

func removePluginStaging(plugin *v1.UIPluginEntry) error {
	dir, err := pluginStagingDir(plugin)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func syncPluginStaging(entries map[string]*UIPlugin) error {
	dirs, err := filepath.Glob(filepath.Join(FSCacheRootDir+"-downloads", "*", "*"))
	if err != nil {
		return err
	}
	var errs error
	for _, dir := range dirs {
		entry := entries[filepath.Base(filepath.Dir(dir))]
		if entry == nil || entry.Version != filepath.Base(dir) || entry.NoCache {
			if err := os.RemoveAll(dir); err != nil {
				errs = errors.Join(errs, fmt.Errorf("failed to remove abandoned download %q: %w", dir, err))
			}
		}
	}
	return errs
}

func (c FSCache) cacheCompressedEndpoint(plugin *v1.UIPluginEntry) error {
	staging, err := createPluginStagingDir(plugin)
	if err != nil {
		return err
	}
	archive := filepath.Join(staging, "bundle")
	keepPartial, err := downloadBundle(plugin.CompressedEndpoint, archive)
	if !keepPartial {
		defer func() {
			if err := os.RemoveAll(staging); err != nil {
				logrus.Warnf("failed to clean up compressed download: %v", err)
			}
		}()
	}
	if err != nil {
		return err
	}

	// Extract away from the served directory so a failed extraction cannot
	// make a later reconciliation mistake an incomplete plugin for a cached one.
	bundle, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer bundle.Close()
	extracted, err := os.MkdirTemp(staging, "extracted-")
	if err != nil {
		return err
	}
	if err := Untar(extracted, bundle); err != nil {
		return fmt.Errorf("failed to unpack bundle from URL [%s]: %w", downloadURL(plugin.CompressedEndpoint), err)
	}
	version, err := utils.SecureJoin(extracted, plugin.Version)
	if err != nil {
		return err
	}
	if err := publishPluginVersion(plugin, version); err != nil {
		return fmt.Errorf("failed to publish bundle from URL [%s]: %w", downloadURL(plugin.CompressedEndpoint), err)
	}
	return nil
}

func publishPluginVersion(plugin *v1.UIPluginEntry, source string) error {
	target, err := utils.SecureJoin(FSCacheRootDir, filepath.Join(plugin.Name, plugin.Version))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), os.ModePerm); err != nil {
		return err
	}
	return os.Rename(source, target)
}

// downloadBundle retains partial bytes only when a strong ETag can be used to
// verify the representation on a later request.
func downloadBundle(endpoint, archive string) (bool, error) {
	validatorPath := archive + ".json"
	var previous bundleValidator
	var offset int64
	if data, err := os.ReadFile(validatorPath); err == nil {
		if json.Unmarshal(data, &previous) == nil && previous.Endpoint == endpoint && strongETag(previous.ETag) {
			if info, err := os.Stat(archive); err == nil {
				offset = info.Size()
			}
		}
	}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return false, downloadRequestError(endpoint, err)
	}
	if offset > 0 {
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		req.Header.Set("If-Range", previous.ETag)
	}
	client := pluginDownloadClient()
	resp, err := client.Do(req)
	if err != nil {
		return offset > 0, downloadRequestError(endpoint, err)
	}
	defer resp.Body.Close()

	current := bundleValidator{Endpoint: endpoint, FinalURL: resp.Request.URL.String(), ETag: resp.Header.Get("ETag")}
	expected := resp.ContentLength
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	switch resp.StatusCode {
	case http.StatusOK:
		offset = 0
	case http.StatusPartialContent:
		expected, err = remainingBundleBytes(resp.Header.Get("Content-Range"), offset)
		if err != nil || offset == 0 || current != previous ||
			(resp.ContentLength >= 0 && resp.ContentLength != expected) {
			return false, fmt.Errorf("invalid partial response for URL [%s] at byte %d", downloadURL(endpoint), offset)
		}
		flags = os.O_WRONLY | os.O_APPEND
	default:
		return offset > 0 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable, downloadStatusError(endpoint, resp.StatusCode)
	}
	encoding := resp.Header.Get("Content-Encoding")
	if encoding != "" && !strings.EqualFold(encoding, "identity") {
		return false, fmt.Errorf("unexpected content encoding %q for URL [%s]", encoding, downloadURL(endpoint))
	}
	// Clear the validator before changing the bytes. A restart during a fresh
	// download must never pair its bytes with a validator from an earlier one.
	if err := os.Remove(validatorPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	file, err := os.OpenFile(archive, flags, 0600)
	if err != nil {
		return false, err
	}
	var body io.Reader = resp.Body
	if resp.StatusCode == http.StatusPartialContent {
		body = io.LimitReader(body, expected+1)
	}
	written, copyErr := io.Copy(file, body)
	if err := file.Close(); err != nil {
		return false, errors.Join(copyErr, err)
	}
	if expected >= 0 && written > expected {
		return false, fmt.Errorf("received more bytes than expected from URL [%s]", downloadURL(endpoint))
	}
	if copyErr == nil && expected >= 0 && written < expected {
		copyErr = io.ErrUnexpectedEOF
	}
	if copyErr == nil {
		return false, nil
	}

	err = fmt.Errorf("failed to download URL [%s] after %d bytes downloaded: %w", downloadURL(endpoint), offset+written, copyErr)
	if offset+written > 0 && !resp.Uncompressed && strongETag(current.ETag) {
		data, marshalErr := json.Marshal(current)
		if marshalErr != nil {
			return false, errors.Join(err, marshalErr)
		}
		if writeErr := os.WriteFile(validatorPath, data, 0600); writeErr != nil {
			return false, errors.Join(err, writeErr)
		}
		return true, err
	}
	return false, err
}

func strongETag(etag string) bool {
	return len(etag) >= 2 && etag[0] == '"' && etag[len(etag)-1] == '"'
}

// remainingBundleBytes checks that the response starts at the requested offset
// and describes the rest of the representation.
func remainingBundleBytes(header string, offset int64) (int64, error) {
	value, ok := strings.CutPrefix(header, "bytes ")
	start, value, dash := strings.Cut(value, "-")
	end, total, slash := strings.Cut(value, "/")
	first, startErr := strconv.ParseInt(start, 10, 64)
	last, endErr := strconv.ParseInt(end, 10, 64)
	size, sizeErr := strconv.ParseInt(total, 10, 64)
	if !ok || !dash || !slash || startErr != nil || endErr != nil || sizeErr != nil ||
		first != offset || size <= first || last != size-1 {
		return 0, fmt.Errorf("invalid Content-Range %q", header)
	}
	return size - first, nil
}
