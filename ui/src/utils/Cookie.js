const defaultUrl = new URL(import.meta.env.PB_BACKEND_URL || "../", window.location.href);

// The embedded admin is served under /_/ and its CSP only allows same-origin API calls.
function normalizeUrl(value) {
    if (!value || value === "undefined" || value === "null") return "";
    try {
        const url = new URL(value, window.location.href);
        if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) return "";
        if (import.meta.env.PROD && location.pathname.endsWith("/_/") && url.origin !== location.origin) {
            return "";
        }
        return url.origin + url.pathname.replace(/\/+$/, "");
    } catch {
        return "";
    }
}

export function getBackendUrl() {
    const saved = document.cookie.split("; ").find((cookie) => cookie.startsWith("pbUrl="));
    return normalizeUrl(saved?.slice("pbUrl=".length)) || normalizeUrl(defaultUrl.href);
}

export function setUrlPopup() {
    const current = getBackendUrl();
    const input = window.prompt("后端服务地址", current);
    if (input === null) return;

    const next = normalizeUrl(input.trim() || defaultUrl.href);
    if (!next || next === current) return;

    document.cookie = "pbUrl=" + next + "; Max-Age=31536000; Path=/; SameSite=Lax";
    if (getBackendUrl() === next) window.location.reload();
}
