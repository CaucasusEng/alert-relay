package alertmanager

import (
	"encoding/json"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// wireGroup is the Alertmanager webhook message (notify/webhook.Message plus
// template.Data). Every field uses a tolerant type, so no wire value can fail
// decoding; unknown fields are ignored.
type wireGroup struct {
	Receiver           source.FlexString `json:"receiver"`
	Status             source.FlexString `json:"status"`
	Alerts             json.RawMessage   `json:"alerts"`
	NotificationReason source.FlexString `json:"notification_reason"`
	GroupLabels        source.StringMap  `json:"groupLabels"`
	CommonLabels       source.StringMap  `json:"commonLabels"`
	CommonAnnotations  source.StringMap  `json:"commonAnnotations"`
	RouteLabels        json.RawMessage   `json:"routeLabels"`
	ExternalURL        source.FlexString `json:"externalURL"`
	Version            source.FlexString `json:"version"`
	GroupKey           source.FlexString `json:"groupKey"`
	TruncatedAlerts    source.FlexInt64  `json:"truncatedAlerts"`
}

// wireAlert is template.Alert.
type wireAlert struct {
	Status       source.FlexString `json:"status"`
	Labels       source.StringMap  `json:"labels"`
	Annotations  source.StringMap  `json:"annotations"`
	StartsAt     source.FlexTime   `json:"startsAt"`
	EndsAt       source.FlexTime   `json:"endsAt"`
	GeneratorURL source.FlexString `json:"generatorURL"`
	Fingerprint  source.FlexString `json:"fingerprint"`
}
