package presentation

import (
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

var transferErrorMessages = map[application.ErrorCode]string{
	application.ErrVideoSource: "error.videoSource", application.ErrVideoTool: "error.videoTool", application.ErrVideoMerge: "error.videoMerge",
	application.ErrAttachmentPageURL:          "error.attachmentPageURL",
	application.ErrMediaCacheCleanup:          "error.mediaCacheCleanup",
	application.ErrVideoManifestRead:          "error.videoManifestRead",
	application.ErrVideoCaptionSegmentSize:    "error.videoCaptionSegmentSize",
	application.ErrVideoManifestSize:          "error.videoManifestSize",
	application.ErrAttachmentPageRead:         "error.attachmentPageRead",
	application.ErrAttachmentPageType:         "error.attachmentPageType",
	application.ErrAttachmentPageSize:         "error.attachmentPageSize",
	application.ErrInvalidHeaders:             "error.invalidHeaders",
	application.ErrManagedHeader:              "error.managedHeader",
	application.ErrUnknownProxyMode:           "error.unknownProxyMode",
	application.ErrUnknownDNSMode:             "error.unknownDNSMode",
	application.ErrInvalidProxyAddress:        "error.invalidProxyAddress",
	application.ErrInvalidProxyValue:          "error.invalidProxyValue",
	application.ErrLinksRequired:              "error.linksRequired",
	application.ErrDiskRange:                  "error.diskRange",
	application.ErrInvalidAllocation:          "error.invalidAllocation",
	application.ErrInvalidMirrors:             "error.invalidMirrors",
	application.ErrTorrentNotFound:            "error.torrentNotFound",
	application.ErrVerifyUnsupported:          "error.verifyUnsupported",
	application.ErrTorrentDirectory:           "error.torrentDirectory",
	application.ErrPauseBeforeMoving:          "error.pauseBeforeMoving",
	application.ErrTaskChanged:                "error.taskChanged",
	application.ErrDestinationInUse:           "error.destinationInUse",
	application.ErrEngineMissing:              "error.engineMissing",
	application.ErrTorrentCreationUnsupported: "error.torrentCreationUnsupported",
	application.ErrTorrentPathsRequired:       "error.torrentPathsRequired",
	application.ErrInvalidTracker:             "error.invalidTracker",
	application.ErrTorrentSeed:                "error.torrentSeed",
	application.ErrNegativeRate:               "error.negativeRate",
	application.ErrTaskNotFound:               "error.taskNotFound",
	application.ErrSingleCURLRequired:         "error.singleCURLRequired",
	application.ErrCURLQuoting:                "error.curlQuoting",
	application.ErrCURLMultipleURLs:           "error.curlMultipleURLs",
	application.ErrCURLUnsupportedOperation:   "error.curlUnsupportedOperation",
	application.ErrCURLMissingValue:           "error.curlMissingValue",
	application.ErrCURLRequiresGET:            "error.curlRequiresGET",
	application.ErrCURLMissingHeader:          "error.curlMissingHeader",
	application.ErrCURLMissingCookie:          "error.curlMissingCookie",
	application.ErrCURLMissingLogin:           "error.curlMissingLogin",
	application.ErrCURLMissingFileURL:         "error.curlMissingFileURL",
	application.ErrBTUnsupported:              "error.btUnsupported",
	application.ErrTorrentSelection:           "error.torrentSelection",
	application.ErrStaleTorrentSelection:      "error.staleTorrentSelection",
	application.ErrDuplicateTorrent:           "error.duplicateTorrent",
	application.ErrBatchRemaining:             "error.batchRemaining",
	application.ErrConnectionLimit:            "error.connectionLimit",
	application.ErrInvalidOutputName:          "error.invalidOutputName",
	application.ErrInvalidDirectory:           "error.invalidDirectory",
	application.ErrDirectoryUnavailable:       "error.downloadDirectoryUnavailable",
	application.ErrSingleMirrorTask:           "error.singleMirrorTask",
	application.ErrMixedHeaderOrigins:         "error.mixedHeaderOrigins",
	application.ErrInvalidDefaultDirectory:    "error.invalidDefaultDirectory",
	application.ErrUnknownTheme:               "error.unknownTheme",
	application.ErrConcurrencyRange:           "error.concurrencyRange",
	application.ErrApplyConcurrency:           "error.applyConcurrency",
	application.ErrInvalidSeedPolicy:          "error.invalidSeedPolicy",
	application.ErrBTPortRange:                "error.btPortRange",
	application.ErrBadSubscriptionURL:         "error.badSubscriptionURL",
	application.ErrSubscriptionsUnsupported:   "error.subscriptionsUnsupported",
	application.ErrReadPeers:                  "error.readPeers",
	application.ErrBTPeerLimit:                "error.btPeerLimit",
	application.ErrCommandUnavailable:         "error.commandUnavailable",
	application.ErrSaveQueue:                  "error.saveQueue",
	application.ErrFTPLoginUnneeded:           "error.ftpLoginUnneeded",
	application.ErrInvalidFTPLogin:            "error.invalidFTPLogin",
	application.ErrCorruptQueue:               "error.corruptQueue",
	application.ErrQueueVersion:               "error.queueVersion",
	application.ErrEnginePlatform:             "error.enginePlatform",
	application.ErrEngineDownload:             "error.engineDownload",
	application.ErrEnginePackage:              "error.enginePackage",
	application.ErrEngineStart:                "error.engineStart",
	application.ErrEngineTimeout:              "error.engineTimeout",
	application.ErrEngineExited:               "error.engineExited",
	application.ErrEngineConnection:           "error.engineConnection",
	application.ErrFolderOpen:                 "error.folderOpen",
	application.ErrFileMissing:                "error.fileMissing",
	application.ErrFileDialog:                 "error.fileDialog",
	application.ErrTorrentRead:                "error.torrentRead",
	application.ErrTorrentInvalid:             "error.torrentInvalid",
	application.ErrTorrentVersion:             "error.torrentVersion",
	application.ErrMagnetInvalid:              "error.magnetInvalid",
	application.ErrMagnetMetadata:             "error.magnetMetadata",
	application.ErrTorrentFiles:               "error.torrentFiles",
	application.ErrDownloadAuthorization:      "error.downloadAuthorization",
	application.ErrDownloadChecksum:           "error.downloadChecksum",
	application.ErrDownloadNotFound:           "error.downloadNotFound",
	application.ErrCreateDownloadFile:         "error.downloadFileCreate",
	application.ErrInsufficientDiskSpace:      "error.insufficientDiskSpace",
	application.ErrUnexpected:                 "error.unexpected",
	application.ErrTorrentSourceType:          "error.torrentSourceType",
	application.ErrTorrentExtension:           "error.torrentExtension",
	application.ErrTorrentDestinationIsSource: "error.torrentDestinationIsSource",
	application.ErrTorrentDestinationOverlaps: "error.torrentDestinationOverlaps",
	application.ErrTorrentDestinationType:     "error.torrentDestinationType",
	application.ErrTorrentDestinationConflict: "error.torrentDestinationConflict",
	application.ErrTorrentSourceEmpty:         "error.torrentSourceEmpty",
	application.ErrTorrentSourceChanged:       "error.torrentSourceChanged",
	application.ErrTorrentDestinationChanged:  "error.torrentDestinationChanged",
	application.ErrTorrentMoveCleanup:         "error.torrentMoveCleanup",
	application.ErrTorrentMoveConflict:        "error.torrentMoveConflict",
	application.ErrTorrentFileMissing:         "error.torrentFileMissing",
	application.ErrTorrentFileMismatch:        "error.torrentFileMismatch",
	application.ErrTorrentFileChanged:         "error.torrentFileChanged",
	application.ErrTorrentHashChanged:         "error.torrentHashChanged",
	application.ErrTorrentName:                "error.torrentName",
	application.ErrTorrentPath:                "error.torrentPath",
	application.ErrTorrentFileList:            "error.torrentFileList",
	application.ErrTorrentPieces:              "error.torrentPieces",
	application.ErrTorrentRecord:              "error.torrentRecord",
	application.ErrTooManyRedirects:           "error.tooManyRedirects",
	application.ErrReadSubscription:           "error.readSubscription",
	application.ErrEmptySubscription:          "error.emptySubscription",
	application.ErrReadQueue:                  "error.readQueue",
}

var taskFailureMessages = map[string]string{
	application.FailureResumeUnsupported:    "task.resumeUnsupported",
	application.FailureSourceUnverified:     "task.sourceUnverified",
	application.FailureCheckpointUnverified: "task.checkpointUnverified",
	application.FailureFTPLoginRequired:     "task.ftpLoginRequired",
	application.FailureSourceChanged:        "task.sourceChanged",
	application.FailureSourceUnavailable:    "task.sourceUnavailable",
}

func taskFailureText(locale string, task application.TaskDTO) string {
	if task.VideoRecovery.SubtitleTaskID != "" {
		return i18n.Text(locale, "video.captionRecoveryReason")
	}
	if task.VideoRecovery.Page != "" {
		if task.Failure == application.FailureSourceChanged {
			return i18n.Text(locale, "video.sourceChanged")
		}
		return i18n.Text(locale, "video.rediscoverReason")
	}
	if key := taskFailureMessages[task.Failure]; key != "" {
		return i18n.Text(locale, key)
	}
	if key := transferErrorMessages[application.ErrorCode(task.Failure)]; key != "" {
		return i18n.Text(locale, key)
	}
	if task.Status == "error" {
		return i18n.Text(locale, "task.genericFailure")
	}
	return ""
}
