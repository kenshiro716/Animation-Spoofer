package image

import (
	"errors"
	"fmt"
	"strings"
	"sync"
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
	"github.com/kartFr/Asset-Reuploader/internal/roblox/develop"
	"github.com/kartFr/Asset-Reuploader/internal/roblox/publish"
)

const (
	imageAssetTypeID int32 = 1
	decalAssetTypeID int32 = 13
	imageWorkers           = 4
)

type imageResult struct {
	asset *develop.AssetInfo
	newID int64
	stage string
	err   error
}

type imageJob struct {
	asset          *develop.AssetInfo
	location       string
	allowFallback  bool
	fallbackReason error
}

func getSingleImageLocation(ctx *context.Context, asset *develop.AssetInfo, placeID int64) (string, error) {
	body := assetutils.NewBatchBodyFromIDs([]int64{asset.ID})
	handler, err := assetdelivery.NewBatchHandler(ctx.Client, body, placeID)
	if err != nil {
		return "", err
	}
	locations, err := handler()
	if err != nil {
		return "", err
	}
	if len(locations) == 0 || locations[0] == nil || len(locations[0].Locations) == 0 {
		if len(locations) > 0 && locations[0] != nil && len(locations[0].Errors) > 0 {
			return "", errors.New(locations[0].Errors[0].Message)
		}
		return "", errors.New("asset delivery returned no image location")
	}
	return locations[0].Locations[0].Location, nil
}

func uploadOne(ctx *context.Context, apiKey string, job imageJob, placeID int64, creatorID int64, isGroup bool) imageResult {
	location := job.location
	if location == "" {
		if !job.allowFallback {
			return imageResult{asset: job.asset, stage: "Failed to get image data", err: job.fallbackReason}
		}
		var err error
		location, err = getSingleImageLocation(ctx, job.asset, placeID)
		if err != nil {
			return imageResult{asset: job.asset, stage: "Failed to get image data", err: err}
		}
	}
	ctx.PauseController.WaitIfPaused()
	assetData, err := clientutils.GetRequest(ctx.Client, location)
	if err != nil {
		return imageResult{asset: job.asset, stage: "Failed to download image", err: err}
	}

	uploadHandler, err := publish.NewUploadImageHandler(ctx.Client, apiKey, job.asset.Name, assetData, creatorID, isGroup)
	if err != nil {
		return imageResult{asset: job.asset, stage: "Failed to prepare image upload", err: err}
	}
	newID, err := uploadHandler()
	if err != nil {
		return imageResult{asset: job.asset, stage: "Failed to upload image", err: err}
	}
	return imageResult{asset: job.asset, newID: newID}
}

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
		locationHandler, batchErr := assetdelivery.NewBatchHandler(ctx.Client, body, r.PlaceID)
		var locations []*assetdelivery.AssetLocation
		if batchErr == nil {
			locations, batchErr = locationHandler()
		}
		if batchErr != nil && (strings.Contains(batchErr.Error(), "401") || strings.Contains(batchErr.Error(), "403")) {
			newValue := idsProcessed.Add(int32(len(filtered)))
			logger.Error(uploaderror.NewBatch(int(newValue)-len(filtered), int(newValue), idsToUpload, "Failed to get image locations", batchErr))
			continue
		}
		if batchErr != nil {
			logger.Warn("Bulk image location lookup failed; retrying images individually: ", batchErr)
		}

		// Image creation is an asynchronous Open Cloud operation. A small worker pool
		// overlaps downloads and operation polling while keeping Roblox requests bounded.
		results := make(chan imageResult, len(filtered))
		jobs := make(chan imageJob)
		workerCount := min(imageWorkers, len(filtered))
		var workers sync.WaitGroup
		workers.Add(workerCount)
		for worker := 0; worker < workerCount; worker++ {
			go func() {
				defer workers.Done()
				for job := range jobs {
					results <- uploadOne(ctx, apiKey, job, r.PlaceID, r.CreatorID, r.IsGroup)
				}
			}()
		}

		for index, asset := range filtered {
			if batchErr == nil && index < len(locations) && locations[index] != nil && len(locations[index].Locations) > 0 {
				jobs <- imageJob{asset: asset, location: locations[index].Locations[0].Location}
				continue
			}
			fallbackReason := batchErr
			if fallbackReason == nil && index < len(locations) && locations[index] != nil && len(locations[index].Errors) > 0 {
				fallbackReason = errors.New(locations[index].Errors[0].Message)
			}
			jobs <- imageJob{asset: asset, allowFallback: true, fallbackReason: fallbackReason}
		}
		close(jobs)
		go func() {
			workers.Wait()
			close(results)
		}()

		for upload := range results {
			newValue := idsProcessed.Add(1)
			if upload.err != nil {
				logger.Error(uploaderror.New(int(newValue), idsToUpload, upload.stage, upload.asset, upload.err))
				continue
			}
			logger.Success(uploaderror.New(int(newValue), idsToUpload, "", upload.asset, upload.newID))
			resp.AddItem(response.ResponseItem{OldID: upload.asset.ID, NewID: upload.newID})
		}
	}
	logger.Info(fmt.Sprintf("Processed %d image IDs.", idsProcessed.Load()))
}
