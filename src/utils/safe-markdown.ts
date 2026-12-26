import type { MarkedExtension } from 'marked';
import { escapeHTML } from '../utils';

const SAFE_PROTOCOLS = new Set(['http:', 'https:', 'mailto:', 'tel:']);
// Why: only used to resolve relative links the same way the browser's URL parser would.
const RELATIVE_BASE = 'https://relative.invalid/';

function isSafeHref(href: string): boolean {
    try {
        return SAFE_PROTOCOLS.has(new URL(href, RELATIVE_BASE).protocol);
    } catch {
        return false;
    }
}

// Why: marked does not sanitise, and report summaries are LLM output over outside senders' messages.
export const safeMarkdownExtension: MarkedExtension = {
    tokenizer: {
        // Why: with no HTML tokens all markup falls through to escaped text, including inside <pre>.
        html: () => undefined,
        tag: () => undefined,
    },
    renderer: {
        link({ href, title, tokens }) {
            const label = this.parser.parseInline(tokens);
            const url = href.replace(/&amp;/g, '&');
            if (!isSafeHref(url)) return label;
            const titleAttr = title ? ` title="${escapeHTML(title)}"` : '';
            // Why: the full escape stops the browser decoding entities into a different scheme.
            return `<a href="${escapeHTML(url)}"${titleAttr}>${label}</a>`;
        },
        // Why: a remote image is fetched without a click, so injected text could leak report data.
        image: ({ text }) => escapeHTML(text),
    },
};
