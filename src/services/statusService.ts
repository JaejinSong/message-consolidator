import { api } from '../api';
import { state } from '../state';
import {
    updateWhatsAppStatus,
    updateGmailStatus,
    updateTelegramStatus,
    updateLINEStatus,
    updateSlackStatus,
} from '../renderer';
import { renderConnections, ConnectionsState } from '../renderers/connections-renderer';
import { safeAsync, isStatusConnected } from '../utils';
import { authService } from './authService';

export const checkAllStatus = safeAsync(async (bypassVisibility: boolean = false) => {
    if (state.isFetchingStatus || (!bypassVisibility && document.hidden)) return;

    state.isFetchingStatus = true;
    const snapshot: ConnectionsState = {
        gmail: { connected: false },
        whatsapp: { connected: false },
        telegram: { status: 'disconnected' },
        slack: { connected: false },
        line: { connected: false },
    };
    try {
        await Promise.allSettled([
            api.fetchSlackStatus().then(d => {
                const connected = isStatusConnected(d.status);
                updateSlackStatus(connected, { stale: d.stale === true, lastScanAt: d.last_scan_at });
                snapshot.slack = {
                    connected,
                    stale: d.stale === true,
                    lastScanAt: d.last_scan_at,
                    userToken: d.user_token,
                    userTokenSlackId: d.user_token_slack_id,
                };
            }),
            api.fetchWhatsAppStatus().then(d => {
                if (!d) return;
                const connected = isStatusConnected(d.status);
                state.waConnected = connected;
                updateWhatsAppStatus(d.status);
                snapshot.whatsapp = { connected, deviceName: d.device_name };
            }),
            authService.checkGmailStatus().then(d => {
                state.gmailConnected = d.connected;
                updateGmailStatus(d.connected, d.email, { stale: d.stale === true, lastScanAt: d.last_scan_at });
                snapshot.gmail = { connected: d.connected, email: d.email, stale: d.stale === true, lastScanAt: d.last_scan_at };
            }),
            api.fetchTelegramStatus().then(d => {
                if (!d) return;
                updateTelegramStatus(d.status);
                snapshot.telegram = {
                    status: d.status,
                    hasCredentials: d.has_credentials,
                    phoneMasked: d.phone_masked,
                    appIdMasked: d.app_id_masked,
                };
            }).catch(() => updateTelegramStatus('disconnected')),
            api.fetchLINEStatus().then(d => {
                const connected = d?.status === 'connected';
                updateLINEStatus(d?.status ?? 'disconnected');
                snapshot.line = { connected };
            }).catch(() => updateLINEStatus('disconnected'))
        ]);
        renderConnections(snapshot);
    } finally {
        state.isFetchingStatus = false;
    }
    // Why: status polling sees a dead idle session first; without the overlay the page renders empty.
}, { triggerAuthOverlay: true });
