package api

import (
	"errors"
	"net/http"
	"strconv"

	"web-music-player/internal/models"

	"github.com/gin-gonic/gin"
)

type createQueueRequest struct {
	Name string `json:"name"`
}

type createDraftQueueRequest struct {
	SourceKind    string `json:"source_kind"`
	SourceID      *int   `json:"source_id"`
	SourceDisplay string `json:"source_display"`
	SongIDs       []int  `json:"song_ids"`
	StartIndex    *int   `json:"start_index"`
	StartSongID   *int   `json:"start_song_id"`
}

type queueRevisionRequest struct {
	Revision *int64 `json:"revision"`
}

type updateQueueRequest struct {
	Name     *string `json:"name"`
	IsMain   *bool   `json:"is_main"`
	Revision *int64  `json:"revision"`
}

type saveDraftQueueRequest struct {
	Name     string `json:"name"`
	Revision *int64 `json:"revision"`
}

type addQueueItemsRequest struct {
	SongIDs       []int  `json:"song_ids"`
	Placement     string `json:"placement"`
	AnchorEntryID *int   `json:"anchor_entry_id"`
	Revision      *int64 `json:"revision"`
}

type reorderQueueRequest struct {
	EntryIDs []int  `json:"entry_ids"`
	Revision *int64 `json:"revision"`
}

type advanceQueueRequest struct {
	ExpectedEntryID     *int   `json:"expected_entry_id"`
	ExpectedHeadEntryID *int   `json:"expected_head_entry_id"`
	Revision            *int64 `json:"revision"`
}

type previousQueueRequest struct {
	ExpectedEntryID     *int   `json:"expected_entry_id"`
	ExpectedHeadEntryID *int   `json:"expected_head_entry_id"`
	Revision            *int64 `json:"revision"`
}

type playbackStateRequest struct {
	ExpectedEntryID     *int   `json:"expected_entry_id"`
	ExpectedHeadEntryID *int   `json:"expected_head_entry_id"`
	ResumePositionMS    *int   `json:"resume_position_ms"`
	Revision            *int64 `json:"revision"`
}

func getQueues(c *gin.Context) {
	includeDrafts, err := optionalQueueBool(c, "include_drafts")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !includeDrafts {
		includeDrafts, err = optionalQueueBool(c, "drafts")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	queues, err := models.GetQueues(includeDrafts)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queues)
}

func getActiveQueue(c *gin.Context) {
	queue, err := models.GetActiveQueue()
	if err != nil {
		respondQueueError(c, err)
		return
	}
	if queue == nil {
		c.JSON(http.StatusNotFound, gin.H{
			"code":  "no_active_queue",
			"error": "no active queue",
		})
		return
	}
	c.JSON(http.StatusOK, queue)
}

func getQueueByID(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	queue, err := models.GetQueueByID(queueID)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func createQueue(c *gin.Context) {
	var request createQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue request"})
		return
	}
	queue, err := models.CreateSavedQueue(request.Name)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusCreated, queue)
}

func createDraftQueue(c *gin.Context) {
	var request createDraftQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid draft queue request"})
		return
	}
	queue, err := models.CreateDraftQueue(models.CreateDraftQueueInput{
		SourceKind:    request.SourceKind,
		SourceID:      request.SourceID,
		SourceDisplay: request.SourceDisplay,
		SongIDs:       request.SongIDs,
		StartIndex:    request.StartIndex,
		StartSongID:   request.StartSongID,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusCreated, queue)
}

func activateQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request queueRevisionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue activation request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.ActivateQueue(queueID, revision)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func updateQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request updateQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue update request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.UpdateQueue(queueID, models.QueueUpdateInput{
		Name:     request.Name,
		IsMain:   request.IsMain,
		Revision: revision,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func saveDraftQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request saveDraftQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid save draft request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.SaveDraftQueue(queueID, request.Name, revision)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func deleteQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request queueRevisionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue delete request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	if err := models.DeleteQueue(queueID, revision); err != nil {
		respondQueueError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func addQueueItems(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request addQueueItemsRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue items request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.AddQueueItems(models.AddQueueItemsInput{
		QueueID:       queueID,
		SongIDs:       request.SongIDs,
		Placement:     models.QueueItemPlacement(request.Placement),
		AnchorEntryID: request.AnchorEntryID,
		Revision:      revision,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func removeQueueItem(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	entryID, err := strconv.Atoi(c.Param("entry_id"))
	if err != nil || entryID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue entry id"})
		return
	}
	var request queueRevisionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue item delete request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.RemoveQueueEntry(queueID, entryID, revision)
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func reorderQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request reorderQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue reorder request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	queue, err := models.ReorderQueueEntries(models.ReorderQueueInput{
		QueueID:  queueID,
		EntryIDs: request.EntryIDs,
		Revision: revision,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func advanceQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request advanceQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue advance request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	expectedEntryID, ok := requiredExpectedQueueEntryID(c, request.ExpectedEntryID, request.ExpectedHeadEntryID)
	if !ok {
		return
	}
	queue, err := models.AdvanceQueue(models.AdvanceQueueInput{
		QueueID:         queueID,
		ExpectedEntryID: expectedEntryID,
		Revision:        revision,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func previousQueue(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request previousQueueRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue previous request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	expectedEntryID, valid := optionalExpectedQueueEntryID(c, request.ExpectedEntryID, request.ExpectedHeadEntryID)
	if !valid {
		return
	}
	result, err := models.PreviousQueue(models.PreviousQueueInput{
		QueueID:         queueID,
		ExpectedEntryID: expectedEntryID,
		Revision:        revision,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func updateQueuePlaybackState(c *gin.Context) {
	queueID, ok := queueIDFromParam(c)
	if !ok {
		return
	}
	var request playbackStateRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue playback-state request"})
		return
	}
	revision, ok := requiredQueueRevision(c, request.Revision)
	if !ok {
		return
	}
	expectedEntryID, ok := requiredExpectedQueueEntryID(c, request.ExpectedEntryID, request.ExpectedHeadEntryID)
	if !ok {
		return
	}
	if request.ResumePositionMS == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "resume_position_ms is required"})
		return
	}
	queue, err := models.UpdateQueuePlaybackState(models.PlaybackStateInput{
		QueueID:          queueID,
		ExpectedEntryID:  expectedEntryID,
		Revision:         revision,
		ResumePositionMS: *request.ResumePositionMS,
	})
	if err != nil {
		respondQueueError(c, err)
		return
	}
	c.JSON(http.StatusOK, queue)
}

func queueIDFromParam(c *gin.Context) (int, bool) {
	queueID, err := strconv.Atoi(c.Param("id"))
	if err != nil || queueID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid queue id"})
		return 0, false
	}
	return queueID, true
}

func requiredQueueRevision(c *gin.Context, revision *int64) (int64, bool) {
	if revision == nil || *revision < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a non-negative queue revision is required"})
		return 0, false
	}
	return *revision, true
}

func requiredExpectedQueueEntryID(c *gin.Context, entryID *int, headEntryID *int) (int, bool) {
	resolved, ok := optionalExpectedQueueEntryID(c, entryID, headEntryID)
	if !ok {
		return 0, false
	}
	if resolved == nil || *resolved <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "an expected queue entry id is required"})
		return 0, false
	}
	return *resolved, true
}

func optionalExpectedQueueEntryID(c *gin.Context, entryID *int, headEntryID *int) (*int, bool) {
	if entryID != nil && headEntryID != nil && *entryID != *headEntryID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "expected queue entry fields disagree"})
		return nil, false
	}
	if entryID != nil {
		return entryID, true
	}
	return headEntryID, true
}

func optionalQueueBool(c *gin.Context, key string) (bool, error) {
	value, present := c.GetQuery(key)
	if !present {
		return false, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, errors.New("invalid " + key + " query value")
	}
	return parsed, nil
}

func respondQueueError(c *gin.Context, err error) {
	var queueError *models.QueueError
	if errors.As(err, &queueError) {
		status := http.StatusInternalServerError
		switch queueError.Code {
		case models.QueueErrorNotFound:
			status = http.StatusNotFound
		case models.QueueErrorConflict:
			status = http.StatusConflict
		case models.QueueErrorInvalid:
			status = http.StatusUnprocessableEntity
		case models.QueueErrorExpired:
			status = http.StatusGone
		}
		c.JSON(status, gin.H{"code": queueError.Code, "error": queueError.Message})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "queue operation failed"})
}
