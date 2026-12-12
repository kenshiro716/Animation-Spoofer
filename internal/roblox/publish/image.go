package publish

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/kartFr/Asset-Reuploader/internal/roblox"
)

const maxImageSize = 20 << 20

type imageCreateRequest struct {
	AssetType       string `json:"assetType"`
	DisplayName     string `json:"displayName"`
	Description     string `json:"description"`
	CreationContext struct {
		Creator      map[string]string `json:"creator"`
		AssetPrivacy string            `json:"assetPrivacy"`
	} `json:"creationContext"`
}

type imageOperation struct {
	Path  string `json:"path"`
	Done  bool   `json:"done"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Response struct {
		AssetID json.RawMessage `json:"assetId"`
	} `json:"response"`
}

func imageContentType(data []byte) (string, string, error) {
	if isTGA(data) {
		return "image/tga", "image.tga", nil
	}
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/png":
		return contentType, "image.png", nil
	case "image/jpeg":
		return contentType, "image.jpg", nil
	case "image/bmp", "image/x-ms-bmp":
		return "image/bmp", "image.bmp", nil
	default:
		return "", "", fmt.Errorf("unsupported image format (%s); use PNG, JPEG, or BMP", contentType)
	}
}

func isTGA(data []byte) bool {
	if len(data) < 18 || data[1] > 1 {
		return false
	}
	imageType := data[2]
	switch imageType {
	case 1, 9: // color-mapped, uncompressed or RLE
		if data[1] != 1 {
			return false
		}
	case 2, 3, 10, 11: // true-color or grayscale, uncompressed or RLE
	default:
		return false
	}
	width := binary.LittleEndian.Uint16(data[12:14])
	height := binary.LittleEndian.Uint16(data[14:16])
	if width == 0 || height == 0 || width >= 8000 || height >= 8000 {
		return false
	}
	depth := data[16]
	if imageType == 3 || imageType == 11 {
		return depth == 8 || depth == 16
	}
	return depth == 8 || depth == 15 || depth == 16 || depth == 24 || depth == 32
}

func imageDimensions(data []byte, contentType string) (int, int, bool) {
	switch contentType {
	case "image/png":
		if len(data) < 24 {
			return 0, 0, false
		}
		return int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24])), true
	case "image/bmp", "image/x-ms-bmp":
		if len(data) < 26 {
			return 0, 0, false
		}
		width := int64(int32(binary.LittleEndian.Uint32(data[18:22])))
		height := int64(int32(binary.LittleEndian.Uint32(data[22:26])))
		if width < 0 {
			width = -width
		}
		if height < 0 {
			height = -height
		}
		return int(width), int(height), true
	case "image/tga":
		if len(data) < 18 {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(data[12:14])), int(binary.LittleEndian.Uint16(data[14:16])), true
	case "image/jpeg":
		return jpegDimensions(data)
	default:
		return 0, 0, false
	}
}

func jpegDimensions(data []byte) (int, int, bool) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 0, 0, false
	}
	for offset := 2; offset+4 <= len(data); {
		if data[offset] != 0xff {
			offset++
			continue
		}
		for offset < len(data) && data[offset] == 0xff {
			offset++
		}
		if offset >= len(data) {
			break
		}
		marker := data[offset]
		offset++
		if marker == 0xd8 || marker == 0xd9 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if offset+2 > len(data) {
			break
		}
		segmentLength := int(binary.BigEndian.Uint16(data[offset : offset+2]))
		if segmentLength < 2 || offset+segmentLength > len(data) {
			break
		}
		if (marker >= 0xc0 && marker <= 0xc3) || (marker >= 0xc5 && marker <= 0xc7) || (marker >= 0xc9 && marker <= 0xcb) || (marker >= 0xcd && marker <= 0xcf) {
			if segmentLength < 7 {
				return 0, 0, false
			}
			height := int(binary.BigEndian.Uint16(data[offset+3 : offset+5]))
			width := int(binary.BigEndian.Uint16(data[offset+5 : offset+7]))
			return width, height, width > 0 && height > 0
		}
		offset += segmentLength
	}
	return 0, 0, false
}

// NewUploadImageHandler creates an Image asset with Open Cloud and waits for
// Roblox's asynchronous operation to return the new asset ID.
func NewUploadImageHandler(c *roblox.Client, apiKey, name string, data *bytes.Buffer, creatorID int64, isGroup bool) (func() (int64, error), error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("Open Cloud API key is empty")
	}
	if data == nil || data.Len() == 0 {
		return nil, errors.New("image data is empty")
	}
	if data.Len() > maxImageSize {
		return nil, errors.New("image exceeds the 20 MB upload limit")
	}
	contentType, filename, err := imageContentType(data.Bytes())
	if err != nil {
		return nil, err
	}
	width, height, dimensionsFound := imageDimensions(data.Bytes(), contentType)
	if !dimensionsFound {
		return nil, errors.New("could not read image dimensions")
	}
	if width >= 8000 || height >= 8000 {
		return nil, fmt.Errorf("image dimensions %dx%d exceed Roblox's 8000x8000 limit", width, height)
	}

	creatorField := "userId"
	if isGroup {
		creatorField = "groupId"
	}
	requestData := imageCreateRequest{
		AssetType:   "Image",
		DisplayName: name,
		Description: "",
	}
	requestData.CreationContext.Creator = map[string]string{creatorField: strconv.FormatInt(creatorID, 10)}
	requestData.CreationContext.AssetPrivacy = "OpenUse"
	metadata, err := json.Marshal(requestData)
	if err != nil {
		return nil, err
	}

	var body bytes.Buffer
	multipartWriter := multipart.NewWriter(&body)
	metadataPart, err := multipartWriter.CreatePart(textprotoHeader("request", "application/json"))
	if err != nil {
		return nil, err
	}
	if _, err := metadataPart.Write(metadata); err != nil {
		return nil, err
	}
	filePart, err := multipartWriter.CreatePart(fileHeader(filename, contentType))
	if err != nil {
		return nil, err
	}
	if _, err := filePart.Write(data.Bytes()); err != nil {
		return nil, err
	}
	if err := multipartWriter.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, "https://apis.roblox.com/assets/v1/assets", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	req.Header.Set("x-api-key", strings.TrimSpace(apiKey))

	return func() (int64, error) {
		resp, err := c.DoRequest(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			return 0, fmt.Errorf("image upload failed: %s: %s", resp.Status, strings.TrimSpace(string(responseBody)))
		}

		var operation imageOperation
		if err := json.NewDecoder(resp.Body).Decode(&operation); err != nil {
			return 0, fmt.Errorf("decode image upload response: %w", err)
		}
		if operation.Path == "" {
			return 0, errors.New("image upload response did not include an operation path")
		}

		operationID := strings.TrimPrefix(operation.Path, "operations/")
		if operationID == operation.Path {
			operationID = operation.Path[strings.LastIndex(operation.Path, "/")+1:]
		}
		statusURL := "https://apis.roblox.com/assets/v1/operations/" + operationID
		pollDelay := 300 * time.Millisecond
		for attempt := 0; attempt < 90; attempt++ {
			if operation.Done {
				if operation.Error != nil {
					return 0, fmt.Errorf("image upload operation failed: %s", operation.Error.Message)
				}
				var assetID int64
				if err := json.Unmarshal(operation.Response.AssetID, &assetID); err != nil {
					var stringID string
					if stringErr := json.Unmarshal(operation.Response.AssetID, &stringID); stringErr != nil {
						return 0, errors.New("image upload operation completed without an asset ID")
					}
					assetID, err = strconv.ParseInt(stringID, 10, 64)
					if err != nil {
						return 0, fmt.Errorf("invalid image asset ID: %w", err)
					}
				}
				if assetID <= 0 {
					return 0, errors.New("image upload operation returned an invalid asset ID")
				}
				return assetID, nil
			}

			time.Sleep(pollDelay)
			statusReq, err := http.NewRequest(http.MethodGet, statusURL, http.NoBody)
			if err != nil {
				return 0, err
			}
			statusReq.Header.Set("x-api-key", strings.TrimSpace(apiKey))
			statusResp, err := c.DoRequest(statusReq)
			if err != nil {
				pollDelay = min(pollDelay+150*time.Millisecond, 1500*time.Millisecond)
				continue
			}
			if statusResp.StatusCode < 200 || statusResp.StatusCode >= 300 {
				responseBody, _ := io.ReadAll(io.LimitReader(statusResp.Body, 1<<20))
				statusResp.Body.Close()
				if statusResp.StatusCode == http.StatusTooManyRequests || statusResp.StatusCode >= 500 {
					pollDelay = min(pollDelay+150*time.Millisecond, 1500*time.Millisecond)
					continue
				}
				return 0, fmt.Errorf("image upload status failed: %s: %s", statusResp.Status, strings.TrimSpace(string(responseBody)))
			}
			var nextOperation imageOperation
			decodeErr := json.NewDecoder(statusResp.Body).Decode(&nextOperation)
			statusResp.Body.Close()
			if decodeErr != nil {
				pollDelay = min(pollDelay+150*time.Millisecond, 1500*time.Millisecond)
				continue
			}
			operation = nextOperation
			pollDelay = min(pollDelay+150*time.Millisecond, 1500*time.Millisecond)
		}
		return 0, errors.New("timed out waiting for Roblox to process the image")
	}, nil
}

// Helpers keep MIME headers exact while avoiding user-controlled header values.
func textprotoHeader(name, contentType string) textproto.MIMEHeader {
	return textproto.MIMEHeader{
		"Content-Disposition": []string{"form-data; name=\"" + name + "\""},
		"Content-Type":        []string{contentType},
	}
}

func fileHeader(filename, contentType string) textproto.MIMEHeader {
	return textproto.MIMEHeader{
		"Content-Disposition": []string{"form-data; name=\"fileContent\"; filename=\"" + filename + "\""},
		"Content-Type":        []string{contentType},
	}
}
