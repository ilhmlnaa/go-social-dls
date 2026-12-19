package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"twitter-down/internal/utils"
)

const redditUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var (
	redditPostIDRe  = regexp.MustCompile(`/(?:comments|gallery)/([a-zA-Z0-9]+)`)
	redditSharePath = regexp.MustCompile(`/s/[a-zA-Z0-9]+`)
	redditBareIDRe  = regexp.MustCompile(`^[a-zA-Z0-9]{5,10}$`)
	redditBaseHref  = regexp.MustCompile(`<base href="([^"]+)"`)
)

var (
	ErrInvalidRedditURL = errors.New("invalid Reddit URL")
	ErrRedditNoMedia    = errors.New("no media found in Reddit post")
)

// Fallback redlib instances untuk resolve share link kalau Google Translate
// proxy sedang tidak bisa dipakai.
var redlibInstances = []string{
	"https://reddit.rtrace.io",
	"https://safereddit.com",
	"https://redlib.catsarch.com",
}

type RedditVideoInfo struct {
	URL      string `json:"url,omitempty"`
	HLS      string `json:"hls,omitempty"`
	DASH     string `json:"dash,omitempty"`
	HasAudio *bool  `json:"has_audio,omitempty"`
	Duration int    `json:"duration,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

type RedditResult struct {
	PostID    string
	Title     string
	Subreddit string
	Author    string
	Permalink string
	Images    []string
	Videos    []RedditVideoInfo
}

type redditVideo struct {
	FallbackURL string `json:"fallback_url"`
	HLSURL      string `json:"hls_url"`
	DASHURL     string `json:"dash_url"`
	HasAudio    *bool  `json:"has_audio"`
	Duration    int    `json:"duration"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
}

type redditMediaMeta struct {
	Status string `json:"status"`
	E      string `json:"e"`
	M      string `json:"m"`
	S      struct {
		U string `json:"u"`
		X int    `json:"x"`
		Y int    `json:"y"`
	} `json:"s"`
	P []struct {
		U string `json:"u"`
		X int    `json:"x"`
		Y int    `json:"y"`
	} `json:"p"`
}

type redditPost struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Subreddit     string `json:"subreddit"`
	Author        string `json:"author"`
	Permalink     string `json:"permalink"`
	URL           string `json:"url"`
	URLOverridden string `json:"url_overridden_by_dest"`
	PostHint      string `json:"post_hint"`
	IsVideo       bool   `json:"is_video"`
	IsGallery     bool   `json:"is_gallery"`
	Preview       *struct {
		Images []struct {
			Source struct {
				URL string `json:"url"`
			} `json:"source"`
		} `json:"images"`
	} `json:"preview"`
	Media *struct {
		RedditVideo *redditVideo `json:"reddit_video"`
	} `json:"media"`
	GalleryData *struct {
		Items []struct {
			MediaID string `json:"media_id"`
		} `json:"items"`
	} `json:"gallery_data"`
	MediaMetadata map[string]redditMediaMeta `json:"media_metadata"`
}

type RedditService struct {
	client   *http.Client
	hasProxy bool
}

func NewRedditService() *RedditService {
	return &RedditService{
		client:   utils.NewHTTPClient("reddit", 20*time.Second),
		hasProxy: utils.ProxyForProvider("reddit") != "",
	}
}

func isRedditHost(host string) bool {
	host = strings.ToLower(host)
	return host == "reddit.com" || strings.HasSuffix(host, ".reddit.com") ||
		host == "redd.it" || strings.HasSuffix(host, ".redd.it")
}

// GetMedia menerima URL post Reddit, share link (/r/<sub>/s/<code>), link
// redd.it, /gallery/<id>, atau id mentah.
func (s *RedditService) GetMedia(input string) (*RedditResult, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("empty input")
	}

	postID, err := s.resolvePostID(input)
	if err != nil {
		return nil, err
	}

	post, err := s.fetchPost(postID)
	if err != nil {
		return nil, err
	}

	images, videos := post.extractMedia()
	if len(images) == 0 && len(videos) == 0 {
		return nil, ErrRedditNoMedia
	}

	permalink := post.Permalink
	if permalink == "" {
		permalink = fmt.Sprintf("/r/%s/comments/%s/", post.Subreddit, post.ID)
	}

	return &RedditResult{
		PostID:    postID,
		Title:     post.Title,
		Subreddit: post.Subreddit,
		Author:    post.Author,
		Permalink: "https://www.reddit.com" + permalink,
		Images:    images,
		Videos:    videos,
	}, nil
}

// resolvePostID mengubah input jadi id post (mis. "1y9seij").
func (s *RedditService) resolvePostID(input string) (string, error) {
	if redditBareIDRe.MatchString(input) {
		return strings.ToLower(input), nil
	}

	raw := input
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidRedditURL, err)
	}
	if !isRedditHost(u.Hostname()) {
		return "", fmt.Errorf("%w: not a reddit.com/redd.it host", ErrInvalidRedditURL)
	}

	if redditSharePath.MatchString(u.Path) {
		canonical, err := s.resolveShareLink(u)
		if err != nil {
			return "", err
		}
		u, err = url.Parse(canonical)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrInvalidRedditURL, err)
		}
	}

	if m := redditPostIDRe.FindStringSubmatch(u.Path); len(m) == 2 {
		return strings.ToLower(m[1]), nil
	}

	// redd.it/<id>
	if strings.HasSuffix(strings.ToLower(u.Hostname()), "redd.it") {
		if seg := strings.Trim(u.Path, "/"); redditBareIDRe.MatchString(seg) {
			return strings.ToLower(seg), nil
		}
	}

	return "", fmt.Errorf("%w: post id not found", ErrInvalidRedditURL)
}

// resolveShareLink mengubah /r/<sub>/s/<code> jadi URL post canonical.
func (s *RedditService) resolveShareLink(u *url.URL) (string, error) {
	// 1. Kalau ada proxy, Reddit sendiri yang redirect (paling akurat).
	if s.hasProxy {
		if loc, err := s.headLocation(u.String()); err == nil && redditPostIDRe.MatchString(loc) {
			return loc, nil
		}
	}

	// 2. Lewat Google Translate proxy: fetch dilakukan dari IP Google,
	//    jadi tidak kena blokir datacenter Reddit. Halaman hasilnya memuat
	//    <base href> ke URL post canonical.
	tr := url.URL{
		Scheme:   "https",
		Host:     "www-reddit-com.translate.goog",
		Path:     u.Path,
		RawQuery: u.RawQuery,
	}
	q := tr.Query()
	q.Set("_x_tr_sl", "auto")
	q.Set("_x_tr_tl", "en")
	q.Set("_x_tr_hl", "en")
	tr.RawQuery = q.Encode()

	req, err := http.NewRequest(http.MethodGet, tr.String(), nil)
	if err == nil {
		req.Header.Set("User-Agent", redditUserAgent)
		resp, err := s.client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()

			if m := redditPostIDRe.FindStringSubmatch(resp.Request.URL.Path); len(m) == 2 {
				return resp.Request.URL.String(), nil
			}
			if m := redditBaseHref.FindStringSubmatch(string(body)); len(m) == 2 {
				if base, err := url.Parse(html.UnescapeString(m[1])); err == nil && redditPostIDRe.MatchString(base.Path) {
					return base.String(), nil
				}
			}
		}
	}

	// 3. Fallback: redlib instances (kalau ada yang sedang hidup).
	for _, base := range redlibInstances {
		if loc, err := s.headLocation(strings.TrimRight(base, "/") + u.Path); err == nil && strings.Contains(loc, "/comments/") {
			return loc, nil
		}
	}

	return "", errors.New("failed to resolve Reddit share link")
}

// headLocation melakukan HEAD tanpa mengikuti redirect dan mengembalikan
// header Location.
func (s *RedditService) headLocation(rawURL string) (string, error) {
	client := utils.NewHTTPClientWithRedirect("reddit", 15*time.Second, func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	})
	req, err := http.NewRequest(http.MethodHead, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", redditUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("no redirect (status %d)", resp.StatusCode)
	}
	// Location bisa relatif; selesaikan terhadap URL asal.
	base, err := url.Parse(rawURL)
	if err != nil {
		return loc, nil
	}
	if parsed, err := url.Parse(loc); err == nil {
		return base.ResolveReference(parsed).String(), nil
	}
	return loc, nil
}

func (s *RedditService) fetchPost(id string) (*redditPost, error) {
	var errs []string

	// 1. JSON resmi Reddit. Tanpa proxy, IP datacenter selalu 403.
	if s.hasProxy {
		post, err := s.fetchFromReddit(id)
		if err == nil {
			return post, nil
		}
		errs = append(errs, "reddit: "+err.Error())
	}

	// 2. Arctic Shift (arsip Reddit publik, data praktis live).
	post, err := s.fetchFromArchive("https://arctic-shift.photon-reddit.com/api/posts/ids?ids=t3_" + id)
	if err == nil {
		return post, nil
	}
	errs = append(errs, "arctic-shift: "+err.Error())

	// 3. PullPush (arsip cadangan).
	post, err = s.fetchFromArchive("https://api.pullpush.io/reddit/search/submission/?ids=" + id)
	if err == nil {
		return post, nil
	}
	errs = append(errs, "pullpush: "+err.Error())

	return nil, fmt.Errorf("failed to fetch Reddit post %s (%s)", id, strings.Join(errs, "; "))
}

func (s *RedditService) fetchFromReddit(id string) (*redditPost, error) {
	req, err := http.NewRequest(http.MethodGet, "https://www.reddit.com/comments/"+id+".json?raw_json=1", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", redditUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}

	// Reddit mengembalikan [listing post, listing komentar].
	var listings []struct {
		Data struct {
			Children []struct {
				Data redditPost `json:"data"`
			} `json:"children"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &listings); err != nil {
		return nil, fmt.Errorf("failed to parse reddit JSON: %w", err)
	}
	if len(listings) == 0 || len(listings[0].Data.Children) == 0 {
		return nil, errors.New("post not found in reddit response")
	}
	post := listings[0].Data.Children[0].Data
	post.ID = id
	return &post, nil
}

func (s *RedditService) fetchFromArchive(endpoint string) (*redditPost, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(700 * time.Millisecond)
		}

		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", redditUserAgent)
		req.Header.Set("Accept", "application/json")

		resp, err := s.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("upstream status %d", resp.StatusCode)
			continue
		}

		var parsed struct {
			Data  []redditPost `json:"data"`
			Error *string      `json:"error"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			lastErr = fmt.Errorf("failed to parse response: %w", err)
			continue
		}
		if parsed.Error != nil && *parsed.Error != "" {
			// Contoh: "Timeout. Maybe slow down a bit" — layak dicoba ulang.
			lastErr = errors.New(*parsed.Error)
			continue
		}
		if len(parsed.Data) == 0 {
			lastErr = errors.New("post not found")
			continue
		}
		return &parsed.Data[0], nil
	}
	if lastErr == nil {
		lastErr = errors.New("unknown error")
	}
	return nil, lastErr
}

func isDirectImageURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".gif", ".webp"} {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

// extractMedia mengumpulkan URL gambar (gallery / single image / preview)
// dan info video (v.redd.it) dari data post Reddit.
func (p *redditPost) extractMedia() ([]string, []RedditVideoInfo) {
	images := []string{}
	seen := map[string]bool{}
	addImage := func(raw string) {
		u := strings.TrimSpace(html.UnescapeString(raw))
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		images = append(images, u)
	}

	// 1. Gallery: urut sesuai gallery_data.items, pakai sumber full-res (s.u).
	if p.GalleryData != nil {
		for _, item := range p.GalleryData.Items {
			meta, ok := p.MediaMetadata[item.MediaID]
			if !ok || meta.Status != "valid" {
				continue
			}
			if meta.E != "" && meta.E != "Image" && meta.E != "GIF" {
				continue
			}
			if meta.S.U != "" {
				addImage(meta.S.U)
			} else if len(meta.P) > 0 {
				addImage(meta.P[len(meta.P)-1].U)
			}
		}
	}

	// 2. Single image post (i.redd.it, i.imgur.com, gambar eksternal langsung).
	if len(images) == 0 {
		raw := p.URLOverridden
		if raw == "" {
			raw = p.URL
		}
		if isDirectImageURL(raw) {
			addImage(raw)
		}
	}

	// 3. Fallback: preview image Reddit.
	if len(images) == 0 && p.Preview != nil && p.PostHint == "image" {
		for _, im := range p.Preview.Images {
			addImage(im.Source.URL)
		}
	}

	// 4. Video v.redd.it.
	videos := []RedditVideoInfo{}
	if p.Media != nil && p.Media.RedditVideo != nil {
		rv := p.Media.RedditVideo
		if rv.FallbackURL != "" || rv.HLSURL != "" || rv.DASHURL != "" {
			videos = append(videos, RedditVideoInfo{
				URL:      rv.FallbackURL,
				HLS:      rv.HLSURL,
				DASH:     rv.DASHURL,
				HasAudio: rv.HasAudio,
				Duration: rv.Duration,
				Width:    rv.Width,
				Height:   rv.Height,
			})
		}
	}

	return images, videos
}
