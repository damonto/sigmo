package esimtransfer

import (
	"strings"

	"github.com/damonto/sigmo/internal/app/websheet"
)

type wsMessageType string

const (
	wsTypeSource          wsMessageType = "source"
	wsTypeSourceReady     wsMessageType = "source_ready"
	wsTypeProfiles        wsMessageType = "profiles"
	wsTypeSourceSelected  wsMessageType = "source_selected"
	wsTypeStart           wsMessageType = "start"
	wsTypeProgress        wsMessageType = "progress"
	wsTypePreview         wsMessageType = "preview"
	wsTypeUserInput       wsMessageType = "user_input"
	wsTypeSourceDeletion  wsMessageType = "source_deletion"
	wsTypeWebsheet        wsMessageType = "websheet"
	wsTypeCardRequest     wsMessageType = "card_request"
	wsTypeCardResponse    wsMessageType = "card_response"
	wsTypeCardInvalidated wsMessageType = "card_invalidated"
	wsTypeCancel          wsMessageType = "cancel"
	wsTypeCompleted       wsMessageType = "completed"
	wsTypeError           wsMessageType = "error"
)

type wsErrorCode string

const (
	wsCodeRemoteFailed      wsErrorCode = "transfer_remote_failed"
	wsCodeRemoteUnsupported wsErrorCode = "transfer_remote_unsupported"
	wsCodeResultUncertain   wsErrorCode = "transfer_result_uncertain"
)

// transferStage also carries progress values supplied by the provisioning library.
type transferStage string

const (
	stageWaitingAuthorization transferStage = "waiting_authorization"
	stagePreparing            transferStage = "preparing"
	stageCarrier              transferStage = "carrier"
	stageWebsheet             transferStage = "websheet"
	stageDownloading          transferStage = "downloading"
	stageEnabling             transferStage = "enabling"
	stageCompleting           transferStage = "completing"
	stageDeleting             transferStage = "deleting"
)

type wsClientMessage struct {
	Version    int           `json:"version,omitempty"`
	Card       *cardReply    `json:"card,omitempty"`
	Type       wsMessageType `json:"type"`
	SEID       string        `json:"seId,omitempty"`
	SourceType SourceType    `json:"sourceType,omitempty"`
	SourceID   string        `json:"sourceId,omitempty"`
	ProfileID  string        `json:"profileId,omitempty"`
	SourceIMEI string        `json:"sourceImei,omitempty"`
	SourceURL  string        `json:"sourceUrl,omitempty"`
	Accept     *bool         `json:"accept,omitempty"`
	Response   string        `json:"response,omitempty"`
}

type wsServerMessage struct {
	RecordNotSaved bool               `json:"recordNotSaved,omitempty"`
	Version        int                `json:"version,omitempty"`
	Card           *cardRequest       `json:"card,omitempty"`
	Profiles       []ProfileResponse  `json:"profiles,omitempty"`
	Type           wsMessageType      `json:"type"`
	Stage          transferStage      `json:"stage,omitempty"`
	Message        string             `json:"message,omitempty"`
	ICCID          string             `json:"iccid,omitempty"`
	Input          *wsUserInputPrompt `json:"input,omitempty"`
	Profile        *downloadPreview   `json:"profile,omitempty"`
	Websheet       *websheet.Info     `json:"websheet,omitempty"`
	SourceProfile  *ProfileResponse   `json:"sourceProfile,omitempty"`
	SourceName     string             `json:"sourceName,omitempty"`
	Code           wsErrorCode        `json:"code,omitempty"`
}

// valid checks the required payload for each outgoing transfer message.
func (m wsServerMessage) valid() bool {
	switch m.Type {
	case wsTypeProgress:
		return m.Stage != ""
	case wsTypePreview:
		return m.Profile != nil
	case wsTypeUserInput:
		return m.Input != nil
	case wsTypeSourceDeletion:
		return strings.TrimSpace(m.ICCID) != ""
	case wsTypeWebsheet:
		return m.Websheet != nil && m.Websheet.ID != "" && m.Websheet.EmbedURL != ""
	case wsTypeSourceSelected:
		return m.Version == peerVersion && validPeerProfile(m.SourceProfile)
	case wsTypeSourceReady:
		return m.Version == remoteCardVersion
	case wsTypeCardRequest:
		return m.Card != nil
	case wsTypeProfiles, wsTypeCompleted, wsTypeError:
		return true
	default:
		return false
	}
}

type wsUserInputPrompt struct {
	Text         string `json:"text"`
	AcceptLabel  string `json:"acceptLabel,omitempty"`
	RejectLabel  string `json:"rejectLabel,omitempty"`
	FreeText     bool   `json:"freeText"`
	FreeTextHint string `json:"freeTextHint,omitempty"`
}

type downloadPreview struct {
	ICCID               string               `json:"iccid"`
	ServiceProviderName string               `json:"serviceProviderName"`
	ProfileName         string               `json:"profileName"`
	ProfileNickname     string               `json:"profileNickname,omitempty"`
	ProfileState        string               `json:"profileState"`
	ProfileOwner        ProfileOwnerResponse `json:"profileOwner"`
	Icon                string               `json:"icon,omitempty"`
	RegionCode          string               `json:"regionCode,omitempty"`
}
