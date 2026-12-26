import { api } from '../api';
import { state } from '../state';
import { updateWhatsAppQR, showWaModal, updateQRTimer } from '../renderer';
import { getErrorMessage } from '../utils';

let qrRefreshInterval: ReturnType<typeof setInterval> | null = null;
let qrTimerInterval: ReturnType<typeof setInterval> | null = null;
const QR_EXPIRY_SECONDS = 20;

const startQRAutoRefresh = () => {
    stopQRAutoRefresh();

    let remaining = QR_EXPIRY_SECONDS;
    updateQRTimer(remaining, QR_EXPIRY_SECONDS);

    qrTimerInterval = setInterval(() => {
        remaining--;
        if (remaining < 0) remaining = 0;
        updateQRTimer(remaining, QR_EXPIRY_SECONDS);
    }, 1000);

    qrRefreshInterval = setInterval(async () => {
        if (state.waConnected) {
            stopQRAutoRefresh();
            return;
        }
        await refreshWhatsAppQR();
    }, QR_EXPIRY_SECONDS * 1000);
};

export const stopQRAutoRefresh = () => {
    if (qrRefreshInterval) clearInterval(qrRefreshInterval);
    if (qrTimerInterval) clearInterval(qrTimerInterval);
};

const refreshWhatsAppQR = async () => {
    try {
        const data = await api.getWhatsAppQR();
        if (data.qr) {
            updateWhatsAppQR('show', data.qr, state.currentLang);
            startQRAutoRefresh();
        }
    } catch (e: unknown) {
        updateWhatsAppQR('error', getErrorMessage(e) || 'Failed to fetch QR', state.currentLang);
        stopQRAutoRefresh();
    }
};

export async function openRelinkQR(): Promise<void> {
    updateWhatsAppQR('generating', null, state.currentLang);
    showWaModal();
    document.getElementById('waQRSection')?.classList.remove('hidden');
    document.getElementById('waConnectedSection')?.classList.add('hidden');

    await refreshWhatsAppQR();
}

export async function linkWithQR(refreshStatus: (bypassVisibility: boolean) => Promise<void>): Promise<void> {
    updateWhatsAppQR('generating', null, state.currentLang);
    await refreshWhatsAppQR();

    const pollStatus = setInterval(async () => {
        await refreshStatus(true);
        if (state.waConnected) {
            clearInterval(pollStatus);
            stopQRAutoRefresh();
            updateWhatsAppQR('success', null, state.currentLang);
        }
    }, 3001);
}
