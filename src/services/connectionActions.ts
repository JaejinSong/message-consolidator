import { state } from '../state';
import { showToast } from '../renderer';
import { openRelinkQR } from '../renderers/whatsapp-qr-flow';
import { api } from '../api';
import { I18N_DATA } from '../locales';
import { safeAsync } from '../utils';
import { I18nDictionary, MessageHandlers, ServiceHandlers } from '../types';
import { authService } from './authService';

type ConnectionHandlers = Omit<ServiceHandlers, keyof MessageHandlers>;

export function createConnectionHandlers(refreshStatus: (bypassVisibility: boolean) => Promise<void>): ConnectionHandlers {
    return {
        onWhatsAppLogout: safeAsync(async () => {
            const lang = state.currentLang || 'en';
            const i18n = (I18N_DATA as I18nDictionary)[lang] ?? (I18N_DATA as I18nDictionary)['en'];
            if (!confirm(i18n.logoutConfirm!)) return;
            await api.logoutWhatsApp();
            showToast(lang === 'ko' ? '로그아웃 되었습니다.' : 'Logged out successfully.', 'success');
            refreshStatus(true);
        }, { triggerAuthOverlay: true }),
        onWhatsAppRelink: safeAsync(async () => {
            await openRelinkQR();
        }, { triggerAuthOverlay: true }),
        onGmailDisconnect: safeAsync(async () => {
            const lang = state.currentLang || 'en';
            const i18n = (I18N_DATA as I18nDictionary)[lang] || (I18N_DATA as I18nDictionary)['en'];
            if (!confirm(i18n.disconnectConfirm!)) return;
            const success = await authService.disconnectGmail();
            if (success) {
                showToast(lang === 'ko' ? '연동이 해제되었습니다.' : 'Disconnected successfully.', 'success');
                refreshStatus(true);
                document.getElementById('gmailModal')?.classList.add('hidden');
            } else {
                showToast(lang === 'ko' ? '연동 해제 실패' : 'Failed to disconnect.', 'error');
            }
        }, { triggerAuthOverlay: true }),
        onGmailConnect: () => {
            authService.connectGmail();
        }
    };
}
