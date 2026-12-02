import type { BackendNode } from "@/types/uulink";

const BACKENDS_KEY = "uulink.backends.v1";
const ACTIVE_BACKEND_KEY = "uulink.activeBackendId.v1";

export function normalizeBackendUrl(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  const withScheme = /^https?:\/\//i.test(trimmed) ? trimmed : `http://${trimmed}`;
  return withScheme.replace(/\/+$/, "");
}

export function displayBackendHost(url: string): string {
  if (!url) {
    if (typeof window !== "undefined" && window.location.host) {
      return window.location.host;
    }
    return "当前同源";
  }
  try {
    const parsed = new URL(url);
    return parsed.host + (parsed.pathname && parsed.pathname !== "/" ? parsed.pathname : "");
  } catch {
    return url;
  }
}

export function isMixedContentRisk(backendUrl: string): boolean {
  if (typeof window === "undefined" || window.location.protocol !== "https:") {
    return false;
  }
  const normalized = normalizeBackendUrl(backendUrl);
  if (!normalized.startsWith("http://")) {
    return false;
  }
  try {
    const { hostname } = new URL(normalized);
    return hostname !== "localhost" && hostname !== "127.0.0.1" && hostname !== "[::1]";
  } catch {
    return false;
  }
}

function defaultSeedBackend(): BackendNode {
  const envBase = (import.meta.env.VITE_API_BASE || "").trim();
  if (envBase) {
    return {
      id: "default-local",
      name: "默认节点",
      url: normalizeBackendUrl(envBase),
    };
  }
  return {
    id: "default-local",
    name: "本机节点",
    url: "http://127.0.0.1:19800",
  };
}

export function loadBackendsState(): { backends: BackendNode[]; activeId: string } {
  let backends: BackendNode[] = [];
  let activeId = "";

  try {
    const raw = localStorage.getItem(BACKENDS_KEY);
    if (raw) {
      const parsed = JSON.parse(raw) as unknown;
      if (Array.isArray(parsed)) {
        backends = parsed.filter(
          (item): item is BackendNode =>
            typeof item === "object" &&
            item !== null &&
            typeof (item as BackendNode).id === "string" &&
            typeof (item as BackendNode).name === "string" &&
            typeof (item as BackendNode).url === "string",
        );
      }
    }
    activeId = localStorage.getItem(ACTIVE_BACKEND_KEY) || "";
  } catch {
    // Ignore storage errors in restricted contexts.
  }

  if (backends.length === 0) {
    const seed = defaultSeedBackend();
    backends = [seed];
    activeId = seed.id;
  }

  // Support one-click deep link import: ?backend=http://host:19800&name=NAS&token=xxx
  if (typeof window !== "undefined" && window.location.search) {
    const params = new URLSearchParams(window.location.search);
    const paramBackend = params.get("backend");
    if (paramBackend) {
      const normalized = normalizeBackendUrl(paramBackend);
      const paramName = params.get("name")?.trim() || displayBackendHost(normalized);
      const paramToken = params.get("token")?.trim() || undefined;
      const existing = backends.find((b) => normalizeBackendUrl(b.url) === normalized);
      if (existing) {
        existing.name = paramName || existing.name;
        if (paramToken !== undefined) existing.token = paramToken;
        activeId = existing.id;
      } else {
        const imported: BackendNode = {
          id: `node-${Date.now()}`,
          name: paramName,
          url: normalized,
          token: paramToken,
        };
        backends = [imported, ...backends];
        activeId = imported.id;
      }
      saveBackendsState(backends, activeId);
      params.delete("backend");
      params.delete("name");
      params.delete("token");
      const cleanSearch = params.toString();
      const cleanUrl = `${window.location.pathname}${cleanSearch ? `?${cleanSearch}` : ""}${window.location.hash}`;
      window.history.replaceState(null, "", cleanUrl);
    }
  }

  if (!backends.some((b) => b.id === activeId)) {
    activeId = backends[0].id;
  }

  return { backends, activeId };
}

export function saveBackendsState(backends: BackendNode[], activeId: string): void {
  try {
    localStorage.setItem(BACKENDS_KEY, JSON.stringify(backends));
    localStorage.setItem(ACTIVE_BACKEND_KEY, activeId);
  } catch {
    // Ignore storage errors in restricted contexts.
  }
}

export function buildShareConsoleLink(node: BackendNode): string {
  if (typeof window === "undefined") return "";
  const url = new URL(window.location.href);
  url.searchParams.set("backend", node.url || window.location.origin);
  url.searchParams.set("name", node.name);
  return url.toString();
}
