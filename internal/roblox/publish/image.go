package publish

import (
	"bytes"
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
	AssetType      string `json:"assetType"`
	DisplayName    string `json:"displayName"`
	Description    string `json:"description"`
	CreationContext struct {
		Creator      map[string]string `json:"creator"`
		AssetPrivacy string            `json:"assetPrivacy"`
	} `json:"creationContext"`
}

type imageOperation struct {
	Path     string `json:"path"`
	Done     bool   `json:"done"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Response struct {
		AssetID json.RawMessage `json:"assetId"`
	} `json:"response"`
}

func imageContentType(data []byte) (string, string, error) {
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

			time.Sleep(2 * time.Second)
			statusReq, err := http.NewRequest(http.MethodGet, statusURL, http.NoBody)
			if err != nil {
				return 0, err
			}
			statusReq.Header.Set("x-api-key", strings.TrimSpace(apiKey))
			statusResp, err := c.DoRequest(statusReq)
			if err != nil {
				return 0, err
			}
			decodeErr := json.NewDecoder(statusResp.Body).Decode(&operation)
			statusResp.Body.Close()
			if decodeErr != nil {
				return 0, fmt.Errorf("decode image upload status: %w", decodeErr)
			}
			if statusResp.StatusCode < 200 || statusResp.StatusCode >= 300 {
				return 0, fmt.Errorf("image upload status failed: %s", statusResp.Status)
			}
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
