package llm

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// An attached image is kept in a message as a short text marker,
// "[image: cat.png #0123456789abcdef.png]". Histories, the /context editor,
// trimming and resume only ever see that text; the picture itself is put in
// when the request is sent. The part after # names the stored copy.
var imageRE = regexp.MustCompile(`\[image: ([^\]\n]*) #([0-9a-f]{16}\.[a-z]{3,4})\]`)

// ImageTokens is the rough prompt size of one image, for the budget.
const ImageTokens = 400

// ImageMarker returns the text that stands for an attached image. file is
// the stored copy (16 hex digits and an extension).
func ImageMarker(name, file string) string {
	name = strings.Map(func(r rune) rune {
		if r == ']' || r == '[' || r < ' ' {
			return '_'
		}
		return r
	}, name)
	return "[image: " + name + " #" + file + "]"
}

// CountImages returns the number of image markers in s.
func CountImages(s string) int {
	if !strings.Contains(s, "[image: ") {
		return 0
	}
	return len(imageRE.FindAllStringIndex(s, -1))
}

// ImageTypes are the accepted image types and the extension of their copy.
var ImageTypes = map[string]string{
	"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/bmp": "bmp", "image/webp": "webp",
}

// Vision says whether a server's model can see images.
type Vision int

// Vision values.
const (
	VisionUnknown Vision = iota // the server does not say: try
	VisionYes
	VisionNo
)

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type wireMessage struct {
	Message
	Content any `json:"content"`
}

type wireRequest struct {
	Request
	Messages []wireMessage `json:"messages"`
}

// encode returns the request body, with image markers in user messages
// replaced by the images, and the stored names of the images it carries.
func (c *Client) encode(req Request) ([]byte, []string, error) {
	any := false
	for _, m := range req.Messages {
		any = any || m.Role == "user" && CountImages(m.Content) > 0
	}
	if !any {
		b, err := json.Marshal(req)
		return b, nil, err
	}
	var sent []string
	out := wireRequest{Request: req}
	for _, m := range req.Messages {
		w := wireMessage{Message: m, Content: m.Content}
		if m.Role == "user" {
			if parts, files := c.parts(m.Content); len(files) > 0 {
				w.Content = parts
				sent = append(sent, files...)
			} else {
				text := ""
				for _, p := range parts {
					text += p.Text
				}
				w.Content = text
			}
		}
		out.Messages = append(out.Messages, w)
	}
	b, err := json.Marshal(out)
	return b, sent, err
}

// parts splits a message at its image markers. An image that cannot be sent
// becomes a short text, so the model does not invent what is in it.
func (c *Client) parts(s string) (parts []contentPart, files []string) {
	text := func(t string) {
		if t == "" {
			return
		}
		if n := len(parts); n > 0 && parts[n-1].Type == "text" {
			parts[n-1].Text += t
			return
		}
		parts = append(parts, contentPart{Type: "text", Text: t})
	}
	pos := 0
	for _, m := range imageRE.FindAllStringSubmatchIndex(s, -1) {
		text(s[pos:m[0]])
		pos = m[1]
		name, file := s[m[2]:m[3]], s[m[4]:m[5]]
		url, why := c.dataURL(file)
		if why != "" {
			text("[image " + name + " is not shown: " + why + "]")
			continue
		}
		parts = append(parts, contentPart{Type: "image_url", ImageURL: &imageURL{URL: url}})
		files = append(files, file)
	}
	text(s[pos:])
	return parts, files
}

func (c *Client) dataURL(file string) (url, why string) {
	if c.Vision == VisionNo {
		return "", "this model cannot see images"
	}
	if c.imageState[file] == imageRefused {
		return "", "the server could not read it"
	}
	if c.LoadImage == nil {
		return "", "the file is missing"
	}
	data, err := c.LoadImage(file)
	if err != nil {
		return "", "the file is missing"
	}
	typ := http.DetectContentType(data)
	if ImageTypes[typ] == "" {
		return "", "it is not an image"
	}
	return "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(data), ""
}

const (
	imageAccepted = 1
	imageRefused  = 2
)

// noteImages remembers which images the server took. When it refuses a
// request, images it never took before are not sent again: otherwise one
// unreadable picture in the history would fail every later request.
func (c *Client) noteImages(files []string, err error) error {
	if len(files) == 0 {
		return err
	}
	if c.imageState == nil {
		c.imageState = map[string]int{}
	}
	if err == nil {
		for _, f := range files {
			c.imageState[f] = imageAccepted
		}
		return nil
	}
	var he *HTTPError
	if !errors.As(err, &he) || (he.Status != 400 && he.Status != 415 && he.Status != 422 && he.Status != 500) ||
		strings.Contains(strings.ToLower(he.Body), "context") {
		return err
	}
	n := 0
	for _, f := range files {
		if c.imageState[f] == 0 {
			c.imageState[f] = imageRefused
			n++
		}
	}
	if n == 0 {
		return err
	}
	return fmt.Errorf("the server refused the attached image (it may not support images, or not this format); later messages go without it: %w", err)
}
