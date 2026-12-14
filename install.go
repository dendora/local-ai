package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// GitHub release helpers for the Windows engine installers (portable, so they are tested on the Mac).

type ghAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // "sha256:<hex>"
}

type ghRelease struct {
	Tag    string    `json:"tag_name"`
	Assets []ghAsset `json:"assets"`
}

func latestRelease(repo string) (ghRelease, error) {
	var r ghRelease
	resp, err := http.Get("https://api.github.com/repos/" + repo + "/releases/latest")
	if err != nil {
		return r, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return r, fmt.Errorf("github %s: HTTP %d", repo, resp.StatusCode)
	}
	return r, json.NewDecoder(resp.Body).Decode(&r)
}

// recentReleases lists a repo's newest releases (llama.cpp's "latest" tag carries no build assets).
func recentReleases(repo string) ([]ghRelease, error) {
	var rs []ghRelease
	resp, err := http.Get("https://api.github.com/repos/" + repo + "/releases?per_page=10")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github %s: HTTP %d", repo, resp.StatusCode)
	}
	return rs, json.NewDecoder(resp.Body).Decode(&rs)
}

// find returns the first asset whose name has the prefix and suffix.
func (r ghRelease) find(prefix, suffix string) (ghAsset, error) {
	for _, a := range r.Assets {
		if strings.HasPrefix(a.Name, prefix) && strings.HasSuffix(a.Name, suffix) {
			return a, nil
		}
	}
	return ghAsset{}, fmt.Errorf("release %s has no asset %s*%s", r.Tag, prefix, suffix)
}

func (a ghAsset) sha256() (string, error) {
	h, ok := strings.CutPrefix(a.Digest, "sha256:")
	if !ok || len(h) != 64 {
		return "", fmt.Errorf("asset %s has no sha256 digest (%q)", a.Name, a.Digest)
	}
	return h, nil
}

// manifestSHA256 finds the sha256 of asset name in an install-manifest.txt: the line that
// names the asset, column 6 (columns split on spaces, tabs, commas or pipes).
func manifestSHA256(manifest, name string) (string, error) {
	for _, l := range strings.Split(manifest, "\n") {
		f := strings.FieldsFunc(l, func(r rune) bool { return r == ' ' || r == '\t' || r == ',' || r == '|' || r == '\r' })
		for _, c := range f {
			if filepath.Base(strings.ReplaceAll(c, `\`, "/")) == name {
				if len(f) >= 6 && len(f[5]) == 64 {
					return strings.ToLower(f[5]), nil
				}
			}
		}
	}
	return "", fmt.Errorf("no sha256 for %s in install-manifest.txt", name)
}

func httpGetString(url string) (string, error) {
	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// fetchVerified downloads url into dir (resumable) and checks sha256; returns the file path.
func fetchVerified(url, sha, dir string) (string, error) {
	p := filepath.Join(dir, filepath.Base(url))
	return p, pullFile(context.Background(), LocalFile{Path: p, File: File{URL: url, SHA256: sha}}, nil,
		func(ev PullEvent) { ev.print(os.Stdout, os.Stderr) })
}

// unzip extracts into dest, refusing paths that leave it.
func unzip(zipPath, dest string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	root := filepath.Clean(dest) + string(os.PathSeparator)
	for _, f := range zr.File {
		target := filepath.Join(dest, f.Name)
		if !strings.HasPrefix(target, root) && filepath.Clean(target) != filepath.Clean(dest) {
			return fmt.Errorf("zip entry %q leaves the target directory", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := extractFile(f, target); err != nil {
			return err
		}
	}
	return nil
}

func extractFile(f *zip.File, target string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// installZips downloads the assets (sha256 verified), and extracts them into a fresh dir.
func installZips(dir, cache string, assets []ghAsset, shas []string) error {
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	var zips []string
	for i, a := range assets {
		p, err := fetchVerified(a.URL, shas[i], cache)
		if err != nil {
			return err
		}
		zips = append(zips, p)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, z := range zips {
		if err := unzip(z, dir); err != nil {
			return err
		}
	}
	return nil
}

// renameBundledNvcuda hides Betelgeuse's bundled bin\nvcuda.dll (it shadows the system driver's).
func renameBundledNvcuda(dir string) error {
	var found string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "nvcuda.dll" && filepath.Base(filepath.Dir(p)) == "bin" && found == "" {
			found = p
		}
		return nil
	})
	if found == "" {
		return nil
	}
	return os.Rename(found, found+".bundled")
}
