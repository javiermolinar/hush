import { realpathSync } from "node:fs";
import { isAbsolute, join, relative, resolve, sep } from "node:path";
import { object } from "../../../server/src/wire.js";
import { BackendError } from "../config.js";
import { readProfileJSON } from "../profile-json.js";

export const channelsConfigLimit = 256 * 1024;
export const channelsConfigName = "channels.json";

export interface BackfillConfig {
  readonly enabled: boolean;
  readonly maxWorkspaces: number;
  readonly maxThreadsPerWorkspace: number;
  readonly maxAgeDays: number;
  readonly mode: "summary";
}

export interface SlackChannelConfig {
  readonly enabled: boolean;
  readonly botToken: string;
  readonly appToken: string;
  readonly ownerUserId: string;
  readonly allowedUserIds: readonly string[];
  readonly private: boolean;
  readonly channels: Readonly<Record<string, string>>;
}

export interface TelegramChannelConfig {
  readonly enabled: boolean;
  readonly botToken: string;
  readonly allowedUserIds: readonly string[];
  readonly chats: Readonly<Record<string, string>>;
  readonly mode: "forum" | "dm";
}

export interface ChannelsConfig {
  readonly enabled: boolean;
  readonly excludePaths: readonly string[];
  readonly backfill: BackfillConfig;
  readonly slack?: SlackChannelConfig;
  readonly telegram?: TelegramChannelConfig;
}

const defaultBackfill: BackfillConfig = {
  enabled: false,
  maxWorkspaces: 10,
  maxThreadsPerWorkspace: 5,
  maxAgeDays: 14,
  mode: "summary",
};

function fail(): never {
  throw new BackendError("configuration");
}

function nonEmptyString(value: unknown, max = 512): string {
  if (typeof value !== "string" || !value || value.length > max || /[\0\r\n]/.test(value) || !value.isWellFormed()) fail();
  return value;
}

function optionalBool(value: unknown, fallback: boolean): boolean {
  if (value === undefined) return fallback;
  if (typeof value !== "boolean") fail();
  return value;
}

function positiveInt(value: unknown, fallback: number, max: number): number {
  if (value === undefined) return fallback;
  if (typeof value !== "number" || !Number.isInteger(value) || value < 1 || value > max) fail();
  return value;
}

function stringList(value: unknown, maxItems = 128, maxLen = 4096): string[] {
  if (value === undefined) return [];
  if (!Array.isArray(value) || value.length > maxItems) fail();
  return value.map(item => nonEmptyString(item, maxLen));
}

function pathMap(value: unknown, maxEntries = 256): Record<string, string> {
  if (value === undefined) return {};
  if (!object(value)) fail();
  const entries = Object.entries(value);
  if (entries.length > maxEntries) fail();
  const out: Record<string, string> = Object.create(null);
  for (const [key, raw] of entries) {
    const id = nonEmptyString(key, 128);
    const dir = nonEmptyString(raw, 4096);
    if (!isAbsolute(dir)) fail();
    out[id] = resolve(dir);
  }
  return out;
}

function assertKnownKeys(raw: Record<string, unknown>, allowed: ReadonlySet<string>): void {
  for (const key of Object.keys(raw)) {
    if (!allowed.has(key)) fail();
  }
}

const TOP_KEYS = new Set(["enabled", "excludePaths", "backfill", "slack", "telegram"]);
const BACKFILL_KEYS = new Set(["enabled", "maxWorkspaces", "maxThreadsPerWorkspace", "maxAgeDays", "mode"]);
const SLACK_KEYS = new Set(["enabled", "botToken", "appToken", "ownerUserId", "allowedUserIds", "private", "channels"]);
const TELEGRAM_KEYS = new Set(["enabled", "botToken", "allowedUserIds", "chats", "mode"]);

function parseBackfill(raw: unknown): BackfillConfig {
  if (raw === undefined) return defaultBackfill;
  if (!object(raw)) fail();
  assertKnownKeys(raw, BACKFILL_KEYS);
  const mode = raw.mode === undefined ? "summary" : raw.mode;
  if (mode !== "summary") fail();
  return {
    enabled: optionalBool(raw.enabled, false),
    maxWorkspaces: positiveInt(raw.maxWorkspaces, defaultBackfill.maxWorkspaces, 100),
    maxThreadsPerWorkspace: positiveInt(raw.maxThreadsPerWorkspace, defaultBackfill.maxThreadsPerWorkspace, 50),
    maxAgeDays: positiveInt(raw.maxAgeDays, defaultBackfill.maxAgeDays, 365),
    mode,
  };
}

function parseSlack(raw: unknown): SlackChannelConfig | undefined {
  if (raw === undefined) return undefined;
  if (!object(raw)) fail();
  assertKnownKeys(raw, SLACK_KEYS);
  const enabled = optionalBool(raw.enabled, true);
  if (!enabled) return undefined;
  const botToken = nonEmptyString(raw.botToken, 512);
  const appToken = nonEmptyString(raw.appToken, 512);
  const ownerUserId = nonEmptyString(raw.ownerUserId, 128);
  const extras = stringList(raw.allowedUserIds, 64, 128);
  const allowedUserIds = [...new Set([ownerUserId, ...extras])];
  return {
    enabled: true,
    botToken,
    appToken,
    ownerUserId,
    allowedUserIds,
    private: optionalBool(raw.private, true),
    channels: pathMap(raw.channels),
  };
}

function parseTelegram(raw: unknown): TelegramChannelConfig | undefined {
  if (raw === undefined) return undefined;
  if (!object(raw)) fail();
  assertKnownKeys(raw, TELEGRAM_KEYS);
  const enabled = optionalBool(raw.enabled, true);
  if (!enabled) return undefined;
  const botToken = nonEmptyString(raw.botToken, 512);
  const allowedUserIds = [...new Set(stringList(raw.allowedUserIds, 64, 128))];
  if (allowedUserIds.length === 0) fail();
  const mode = raw.mode === undefined ? "forum" : raw.mode;
  if (mode !== "forum" && mode !== "dm") fail();
  return {
    enabled: true,
    botToken,
    allowedUserIds,
    chats: pathMap(raw.chats),
    mode,
  };
}

export function parseChannelsConfig(raw: Record<string, unknown>): ChannelsConfig {
  assertKnownKeys(raw, TOP_KEYS);
  const topEnabled = optionalBool(raw.enabled, true);
  const excludePaths = stringList(raw.excludePaths, 128, 4096).map(dir => {
    if (!isAbsolute(dir)) fail();
    return resolve(dir);
  });
  const backfill = parseBackfill(raw.backfill);
  const slack = topEnabled ? parseSlack(raw.slack) : undefined;
  const telegram = topEnabled ? parseTelegram(raw.telegram) : undefined;
  const enabled = topEnabled && !!(slack || telegram);
  return { enabled, excludePaths, backfill, ...(slack && { slack }), ...(telegram && { telegram }) };
}

export async function readChannelsConfig(agentDir: string): Promise<ChannelsConfig | undefined> {
  const raw = await readProfileJSON(join(agentDir, channelsConfigName), channelsConfigLimit);
  if (!raw) return undefined;
  return parseChannelsConfig(raw);
}

function canonicalizePath(dir: string): string {
  const resolved = resolve(dir);
  try {
    return realpathSync(resolved);
  } catch {
    return resolved;
  }
}

export function isPathExcluded(cwd: string, excludePaths: readonly string[]): boolean {
  const target = canonicalizePath(cwd);
  return excludePaths.some(rawPrefix => {
    const prefix = canonicalizePath(rawPrefix);
    const rel = relative(prefix, target);
    return rel === "" || (rel !== ".." && !rel.startsWith(".." + sep) && !isAbsolute(rel));
  });
}
