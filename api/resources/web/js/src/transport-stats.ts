// Read-only WebRTC transport snapshot for session diagnostics. Only numeric
// counters and ICE candidate types are exported; candidate addresses and
// other identifying fields are never copied.
import { iceCandidateType, type IceCandidateType } from "./transport-route";

export interface TransportStats {
  candidatePair: {
    rttMs: number | null;
    availableOutgoingBitrateBps: number | null;
    localCandidateType: IceCandidateType | null;
    remoteCandidateType: IceCandidateType | null;
  } | null;
  transport: {
    bytesSent: number | null;
    bytesReceived: number | null;
    packetsSent: number | null;
    packetsReceived: number | null;
  } | null;
  dataChannel: {
    messagesSent: number | null;
    messagesReceived: number | null;
    bytesSent: number | null;
    bytesReceived: number | null;
  } | null;
}

interface StatValue {
  type?: unknown;
  selected?: unknown;
  selectedCandidatePairId?: unknown;
  localCandidateId?: unknown;
  remoteCandidateId?: unknown;
  candidateType?: unknown;
  currentRoundTripTime?: unknown;
  availableOutgoingBitrate?: unknown;
  bytesSent?: unknown;
  bytesReceived?: unknown;
  packetsSent?: unknown;
  packetsReceived?: unknown;
  messagesSent?: unknown;
  messagesReceived?: unknown;
}

type StatsReport = RTCStatsReport | ReadonlyMap<string, unknown>;

function numberOrNull(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function nonNegativeOrNull(value: unknown): number | null {
  const number = numberOrNull(value);
  return number !== null && number >= 0 ? number : null;
}

function asStat(value: unknown): StatValue | null {
  return value && typeof value === "object" ? value as StatValue : null;
}

function readStats(report: StatsReport | null | undefined): Map<string, StatValue> | null {
  if (!report || typeof (report as { forEach?: unknown }).forEach !== "function") return null;
  const stats = new Map<string, StatValue>();
  const entries = report as { forEach(callback: (value: unknown, key: string) => void): void };
  entries.forEach((value, key) => {
    const stat = asStat(value);
    if (stat) stats.set(String(key), stat);
  });
  return stats.size ? stats : null;
}

function candidateType(stats: Map<string, StatValue>, id: unknown): IceCandidateType | null {
  if (typeof id !== "string") return null;
  const candidate = stats.get(id);
  if (!candidate) return null;
  return iceCandidateType(typeof candidate.candidateType === "string" ? candidate.candidateType : undefined);
}

function dataChannelStats(stats: Map<string, StatValue>): TransportStats["dataChannel"] {
  const channels: StatValue[] = [];
  for (const stat of stats.values()) if (stat.type === "data-channel") channels.push(stat);
  if (!channels.length) return null;
  const total = (field: "messagesSent" | "messagesReceived" | "bytesSent" | "bytesReceived"): number | null => {
    let sum = 0;
    let seen = false;
    for (const stat of channels) {
      const value = nonNegativeOrNull(stat[field]);
      if (value !== null) {
        sum += value;
        seen = true;
      }
    }
    return seen ? sum : null;
  };
  return {
    messagesSent: total("messagesSent"),
    messagesReceived: total("messagesReceived"),
    bytesSent: total("bytesSent"),
    bytesReceived: total("bytesReceived"),
  };
}

export function extractTransportStats(report: StatsReport | null | undefined): TransportStats | null {
  const stats = readStats(report);
  if (!stats) return null;
  const transports: StatValue[] = [];
  for (const stat of stats.values()) if (stat.type === "transport") transports.push(stat);
  let transportStat: StatValue | undefined;
  let pair: StatValue | undefined;
  for (const transport of transports) {
    if (typeof transport.selectedCandidatePairId !== "string") continue;
    const selected = stats.get(transport.selectedCandidatePairId);
    if (selected?.type === "candidate-pair") {
      transportStat = transport;
      pair = selected;
      break;
    }
  }
  if (!pair) {
    for (const stat of stats.values()) {
      if (stat.type === "candidate-pair" && stat.selected === true) {
        pair = stat;
        break;
      }
    }
  }
  if (!transportStat && transports.length) transportStat = transports[0];
  const dataChannel = dataChannelStats(stats);
  if (!pair && !transportStat && !dataChannel) return null;
  const rttSeconds = pair ? nonNegativeOrNull(pair.currentRoundTripTime) : null;
  return {
    candidatePair: pair ? {
      rttMs: rttSeconds === null ? null : rttSeconds * 1000,
      availableOutgoingBitrateBps: nonNegativeOrNull(pair.availableOutgoingBitrate),
      localCandidateType: candidateType(stats, pair.localCandidateId),
      remoteCandidateType: candidateType(stats, pair.remoteCandidateId),
    } : null,
    transport: transportStat ? {
      bytesSent: nonNegativeOrNull(transportStat.bytesSent),
      bytesReceived: nonNegativeOrNull(transportStat.bytesReceived),
      packetsSent: nonNegativeOrNull(transportStat.packetsSent),
      packetsReceived: nonNegativeOrNull(transportStat.packetsReceived),
    } : null,
    dataChannel,
  };
}
