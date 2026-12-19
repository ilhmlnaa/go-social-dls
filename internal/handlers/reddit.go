package handlers

import (
	"errors"
	"fmt"
	"log"

	"github.com/gofiber/fiber/v2"

	"twitter-down/internal/models"
	"twitter-down/internal/services"
)

// RedditDownload mengambil media (gambar/gallery/video) dari sebuah post Reddit.
//
// Query params:
//
//	url : URL post Reddit (https://www.reddit.com/r/<sub>/comments/<id>/...),
//	      share link (https://www.reddit.com/r/<sub>/s/<code>), link redd.it/<id>,
//	      atau id post mentah. Wajib.
func RedditDownload(c *fiber.Ctx) error {
	input := c.Query("url")
	if input == "" {
		return c.Status(fiber.StatusBadRequest).JSON(models.NewErrorResponse(
			"Parameter 'url' is required (URL post atau id)",
			nil,
		))
	}

	svc := services.NewRedditService()
	result, err := svc.GetMedia(input)
	if err != nil {
		log.Printf("[Reddit] Failed: %v", err)
		status := fiber.StatusBadGateway
		message := "Failed to fetch Reddit post"
		switch {
		case errors.Is(err, services.ErrInvalidRedditURL):
			status = fiber.StatusBadRequest
			message = "Invalid Reddit URL"
		case errors.Is(err, services.ErrRedditNoMedia):
			status = fiber.StatusNotFound
			message = "No media found in Reddit post"
		}
		return c.Status(status).JSON(models.NewErrorResponse(message, err))
	}

	data := fiber.Map{
		"post_id":   result.PostID,
		"title":     result.Title,
		"subreddit": result.Subreddit,
		"author":    result.Author,
		"permalink": result.Permalink,
		"count":     len(result.Images),
		"images":    result.Images,
		"source":    "reddit",
	}
	if len(result.Videos) > 0 {
		data["videos"] = result.Videos
	}

	message := fmt.Sprintf("Berhasil mengambil %d gambar dari Reddit", len(result.Images))
	if len(result.Images) == 0 && len(result.Videos) > 0 {
		message = fmt.Sprintf("Berhasil mengambil %d video dari Reddit", len(result.Videos))
	}

	log.Printf("[Reddit] post %s (%s): %d image(s), %d video(s)", result.PostID, result.Subreddit, len(result.Images), len(result.Videos))

	return c.JSON(models.NewSuccessResponse(message, data))
}
