package feishuapp

import (
	appbackend "feidex/internal/adapter/feishu/backend"
	"feidex/internal/adapter/feishu/upgraderender"
	"feidex/internal/application/backendmaintenance"
	"feidex/internal/feishu"
)

func (s backendUpgradeService) startDSHRestartFromMessage(msg *feishu.InboundMessage) error {
	return startMaintenanceRestartFromMessage(
		s.sessionKey,
		msg,
		s.replyCardWithID,
		s.replyInThread(),
		s.backendMaintenance["dsh"].BeginRestart,
		func(messageID, sessionKey string) {
			_ = s.maintenanceRunners["dsh"].Start(backendmaintenance.Operation{MessageID: messageID, SessionKey: sessionKey, Restart: true})
		},
		func(sessionKey string, snapshot appbackend.BackendRestartSnapshot) map[string]any {
			return s.presentation.renderRestartOperationCard(upgraderender.DSHSpec, sessionKey, snapshot)
		},
		func(message string) {
			s.maintenance.FinishDSHRestart("failed", message)
		},
	)
}

func (s backendUpgradeService) startAGYRestartFromMessage(msg *feishu.InboundMessage) error {
	return startMaintenanceRestartFromMessage(
		s.sessionKey,
		msg,
		s.replyCardWithID,
		s.replyInThread(),
		s.backendMaintenance["agy"].BeginRestart,
		func(messageID, sessionKey string) {
			_ = s.maintenanceRunners["agy"].Start(backendmaintenance.Operation{MessageID: messageID, SessionKey: sessionKey, Restart: true})
		},
		func(sessionKey string, snapshot appbackend.BackendRestartSnapshot) map[string]any {
			return s.presentation.renderRestartOperationCard(upgraderender.AGYSpec, sessionKey, snapshot)
		},
		func(message string) {
			s.maintenance.FinishAGYRestart("failed", message)
		},
	)
}
