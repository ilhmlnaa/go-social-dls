package handlers

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/gofiber/fiber/v2"

	"twitter-down/internal/models"
	"twitter-down/internal/utils"
)

const pinterestUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// isPinterestHost membatasi endpoint ke domain Pinterest saja supaya
// parameter url tidak bisa dipakai untuk SSRF ke alamat internal.
func isPinterestHost(host string) bool {
	host = strings.ToLower(host)
	return host == "pin.it" || host == "pinterest.com" || strings.HasSuffix(host, ".pinterest.com")
}

func PinterestDownload(c *fiber.Ctx) error {
	urlPin := strings.TrimSpace(c.Query("url"))
	if urlPin == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.NewErrorResponse(
			"Parameter 'url' is required",
			nil,
		))
	}

	parsed, err := url.Parse(urlPin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !isPinterestHost(parsed.Hostname()) {
		return c.Status(fiber.StatusBadRequest).JSON(models.NewErrorResponse(
			"Invalid Pinterest URL",
			nil,
		))
	}

	client := utils.NewHTTPClient("pinterest", 20*time.Second)
	req, err := http.NewRequest(http.MethodGet, urlPin, nil)
	if err != nil {
		log.Printf("[Pinterest] Failed to build request: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.NewErrorResponse(
			"Failed to build Pinterest request",
			err,
		))
	}

	// Header browser lengkap: Pinterest menolak request tanpa header ini
	// (terutama dari IP yang tidak punya reputasi bagus).
	req.Header.Set("User-Agent", pinterestUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", "https://www.pinterest.com/")
	req.Header.Set("Upgrade-Insecure-Requests", "1")

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[Pinterest] Failed to fetch URL: %v", err)
		return c.Status(fiber.StatusBadGateway).JSON(models.NewErrorResponse(
			"Failed to fetch Pinterest URL",
			err,
		))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		log.Printf("[Pinterest] Failed to read body: %v", err)
		return c.Status(fiber.StatusBadGateway).JSON(models.NewErrorResponse(
			"Failed to read Pinterest page",
			err,
		))
	}

	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 160 {
			snippet = snippet[:160]
		}
		log.Printf("[Pinterest] Upstream returned %d for %s (body: %q)", resp.StatusCode, urlPin, snippet)

		message := fmt.Sprintf("Pinterest returned status %d", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			message = fmt.Sprintf("Pinterest blocked the request (status %d). If this server's IP is blocked, set PROXY_PINTEREST.", resp.StatusCode)
		}
		return c.Status(fiber.StatusBadGateway).JSON(models.NewErrorResponse(
			message,
			fmt.Errorf("pinterest upstream status %d", resp.StatusCode),
		))
	}

	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		log.Printf("[Pinterest] Failed to parse HTML: %v", err)
		return c.Status(fiber.StatusInternalServerError).JSON(models.NewErrorResponse(
			"Failed to parse Pinterest page",
			err,
		))
	}

	imgURL, exists := doc.Find(`meta[property="og:image"]`).Attr("content")
	if !exists || imgURL == "" {
		imgURL, exists = doc.Find(`meta[name="twitter:image"]`).Attr("content")
	}
	if !exists || imgURL == "" {
		return c.Status(fiber.StatusNotFound).JSON(models.NewErrorResponse(
			"No image found in Pinterest pin",
			nil,
		))
	}

	log.Printf("[Pinterest] Successfully fetched image from pin")

	return c.JSON(models.NewSuccessResponse(
		"Images retrieved successfully",
		map[string]interface{}{
			"count":  1,
			"images": []string{imgURL},
			"source": "pinterest",
		},
	))
}
