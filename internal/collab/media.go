package collab

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // image formats for Normalize
	_ "image/jpeg" //
	"image/png"
	"regexp"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
)

// Images of a document live in a media store while it is edited: the
// collaborative state only references them ("media:<id>"), and the module
// embeds them into the file when saving (e.g. into a .docx). Media belong
// to a file id; they are dropped with the file's room (reset, delete,
// prune) and come back from the file when it is opened again.

// MaxImage is the largest image accepted.
const MaxImage = 25 << 20

// Media is the image store of one file.
type Media interface {
	Put(mime string, data []byte) (id string, err error)
	Get(id string) (mime string, data []byte, err error)
}

// MediaSchema returns the media table of a hub; it is a migration step
// after Schema.
func MediaSchema(table string) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s_media (
  file_id INTEGER NOT NULL,
  id      TEXT NOT NULL,
  mime    TEXT NOT NULL,
  data    BLOB NOT NULL,
  PRIMARY KEY (file_id, id)
);`, table)
}

type mediaStore struct {
	h      *Hub
	fileID int64
}

// Media returns the store of a file.
func (h *Hub) Media(fileID int64) Media { return &mediaStore{h, fileID} }

var validMediaID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (m *mediaStore) Put(mime string, data []byte) (string, error) {
	if len(data) == 0 || len(data) > MaxImage {
		return "", ErrTooLarge
	}
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:16])
	_, err := m.h.db.Exec(`INSERT OR IGNORE INTO `+m.h.t("media")+`(file_id, id, mime, data) VALUES(?,?,?,?)`, m.fileID, id, mime, data)
	return id, err
}

func (m *mediaStore) Get(id string) (string, []byte, error) {
	if !validMediaID.MatchString(id) {
		return "", nil, errors.New("invalid image id")
	}
	var mime string
	var data []byte
	err := m.h.db.QueryRow(`SELECT mime, data FROM `+m.h.t("media")+` WHERE file_id=? AND id=?`, m.fileID, id).Scan(&mime, &data)
	if err == sql.ErrNoRows {
		return "", nil, fmt.Errorf("image %s is missing", id)
	}
	return mime, data, err
}

func (h *Hub) dropMedia(fileID int64) {
	h.db.Exec(`DELETE FROM `+h.t("media")+` WHERE file_id=?`, fileID) // the table may not exist for every hub
}

// Image is a normalized picture.
type Image struct {
	Mime          string
	Data          []byte
	Width, Height int
}

// NormalizeImage checks an uploaded picture and converts formats Office
// files cannot hold (WebP, BMP) to PNG. Other formats (SVG, …) are refused.
func NormalizeImage(data []byte) (*Image, error) {
	if len(data) == 0 || len(data) > MaxImage {
		return nil, fmt.Errorf("pictures can be at most %d MB", MaxImage>>20)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("this is not a picture in a supported format (PNG, JPEG, GIF, WebP, BMP)")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 100_000_000 {
		return nil, errors.New("the picture is too large")
	}
	img := &Image{Data: data, Width: cfg.Width, Height: cfg.Height}
	switch format {
	case "png":
		img.Mime = "image/png"
	case "jpeg":
		img.Mime = "image/jpeg"
	case "gif":
		img.Mime = "image/gif"
	default:
		pic, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, errors.New("the picture could not be read")
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, pic); err != nil {
			return nil, err
		}
		img.Mime, img.Data = "image/png", buf.Bytes()
	}
	return img, nil
}
