package image

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/kartFr/Asset-Reuploader/internal/app/assets/shared/assetutils"
	"github.com/kartFr/Asset-Reuploader/internal/app/assets/shared/clientutils"
	"github.com/kartFr/Asset-Reuploader/internal/app/assets/shared/uploaderror"
	"github.com/kartFr/Asset-Reuploader/internal/app/config"
	"github.com/kartFr/Asset-Reuploader/internal/app/context"
	"github.com/kartFr/Asset-Reuploader/internal/app/request"
	"github.com/kartFr/Asset-Reuploader/internal/app/response"
	"github.com/kartFr/Asset-Reuploader/internal/files"
	"github.com/kartFr/Asset-Reuploader/internal/roblox/assetdelivery"
	"github.com/kartFr/Asset-Reuploader/internal/roblox/publish"
)

const (
	imageAssetTypeID int32 = 1
	decalAssetTypeID int32 = 13
)

func Reupload(ctx *context.Context, r *request.Request) {
	logger := ctx.Logger
	resp := ctx.Response

	apiKey, err := files.Read(config.Get("api_key_file"))
	if err != nil || strings.TrimSpace(apiKey) == "" {
		if err == nil {
			err = errors.New("Open Cloud API key is empty")
		}
		logger.Error("Unable to read api-key file: ", err)
		return
	}

	logger.Println("Reuploading images...")
	filter := assetutils.NewFilter(ctx, r, imageAssetTypeID, decalAssetTypeID)
	var idsProcessed atomic.Int32
	idsToUpload := len(r.IDs)

	tasks := assetutils.GetAssetsInfoInChunks(ctx, r)
	for taskIndex, task := range tasks {
		batchSize := min(assetutils.AssetsInfoChunkSize, idsToUpload-taskIndex*assetutils.AssetsInfoChunkSize)
		result := <-task
		if result.Error != nil {
			newValue := idsProcessed.Add(int32(batchSize))
			logger.Error(uploaderror.NewBatch(int(newValue)-batchSize, int(newValue), idsToUpload, "Failed to get assets info", result.Error))
			continue
		}

		filtered := filter(result.Result)
		idsProcessed.Add(int32(batchSize - len(filtered)))
		if len(filtered) == 0 {
			continue
		}

		ids := make([]int64, len(filtered))
		for index, assetInfo := range filtered {
			ids[index] = assetInfo.ID
		}
		body := assetutils.NewBatchBodyFromIDs(ids)
		locationHandler, err := assetdelivery.NewBatchHandler(ctx.Client, body, r.PlaceID)
		if err != nil {
			logger.Error("Failed to create image asset request: ", err)
			continue
		}
		locations, err := locationHandler()
		if err != nil {
			newValue := idsProcessed.Add(int32(len(filtered)))
			logger.Error(uploaderror.NewBatch(int(newValue)-len(filtered), int(newValue), idsToUpload, "Failed to get image locations", err))
			continue
		}

		for index, assetInfo := range filtered {
			if index >= len(locations) || locations[index] == nil || len(locations[index].Locations) == 0 {
				newValue := idsProcessed.Add(1)
				message := "asset delivery returned no image location"
				if index < len(locations) && locations[index] != nil && len(locations[index].Errors) > 0 {
					message = locations[index].Errors[0].Message
				}
				logger.Error(uploaderror.New(int(newValue), idsToUpload, "Failed to get image data", assetInfo, message))
				continue
			}

			ctx.PauseController.WaitIfPaused()
			assetData, err := clientutils.GetRequest(ctx.Client, locations[index].Locations[0].Location)
			if err != nil {
				newValue := idsProcessed.Add(1)
				logger.Error(uploaderror.New(int(newValue), idsToUpload, "Failed to download image", assetInfo, err))
				continue
			}

			uploadHandler, err := publish.NewUploadImageHandler(ctx.Client, apiKey, assetInfo.Name, assetData, r.CreatorID, r.IsGroup)
			if err != nil {
				newValue := idsProcessed.Add(1)
				logger.Error(uploaderror.New(int(newValue), idsToUpload, "Failed to prepare image upload", assetInfo, err))
				continue
			}
			newID, err := uploadHandler()
			if err != nil {
				newValue := idsProcessed.Add(1)
				logger.Error(uploaderror.New(int(newValue), idsToUpload, "Failed to upload image", assetInfo, err))
				continue
			}

			newValue := idsProcessed.Add(1)
			logger.Success(uploaderror.New(int(newValue), idsToUpload, "", assetInfo, newID))
			resp.AddItem(response.ResponseItem{OldID: assetInfo.ID, NewID: newID})
		}
	}
	logger.Info(fmt.Sprintf("Processed %d image IDs.", idsProcessed.Load()))
}
