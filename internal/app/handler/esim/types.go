package esim

import (
	elpa "github.com/damonto/euicc-go/lpa"

	appesim "github.com/damonto/sigmo/internal/app/esim"
)

type UpdateNicknameRequest struct {
	Nickname string `json:"nickname"`
}

type downloadMessageType string

const (
	wsTypeStart                    downloadMessageType = "start"
	wsTypeProgress                 downloadMessageType = "progress"
	wsTypePreview                  downloadMessageType = "preview"
	wsTypeConfirm                  downloadMessageType = "confirm"
	wsTypeConfirmationCode         downloadMessageType = "confirmation_code"
	wsTypeConfirmationCodeRequired downloadMessageType = "confirmation_code_required"
	wsTypeCancel                   downloadMessageType = "cancel"
	wsTypeCompleted                downloadMessageType = "completed"
	wsTypeError                    downloadMessageType = "error"
)

type downloadClientMessage struct {
	Type             downloadMessageType `json:"type"`
	SEID             string              `json:"seId,omitempty"`
	SMDP             string              `json:"smdp,omitempty"`
	ActivationCode   string              `json:"activationCode,omitempty"`
	ConfirmationCode string              `json:"confirmationCode,omitempty"`
	Accept           *bool               `json:"accept,omitempty"`
	Code             string              `json:"code,omitempty"`
}

type downloadServerMessage struct {
	Type                downloadMessageType     `json:"type"`
	Stage               elpa.DownloadStage      `json:"stage,omitempty"`
	Profile             *downloadProfilePreview `json:"profile,omitempty"`
	Message             string                  `json:"message,omitempty"`
	NotificationPending bool                    `json:"notificationPending,omitempty"`
	RecordNotSaved      bool                    `json:"recordNotSaved,omitempty"`
}

type downloadProfilePreview struct {
	ICCID               string               `json:"iccid"`
	ServiceProviderName string               `json:"serviceProviderName"`
	ProfileName         string               `json:"profileName"`
	ProfileNickname     string               `json:"profileNickname,omitempty"`
	ProfileState        string               `json:"profileState"`
	ProfileOwner        appesim.ProfileOwner `json:"profileOwner"`
	Icon                string               `json:"icon,omitempty"`
	RegionCode          string               `json:"regionCode,omitempty"`
}
