// Actual route of the selected transport, derived from the browser's selected
// ICE candidate pair. A route is evidence, never an assumption: unknown
// candidate types prove nothing and must be retried or reported as unverified.

export type IceCandidateType = "host" | "srflx" | "prflx" | "relay" | "unknown";

// A direct route always names both sides of the verified pair. A relay route
// may carry the pair types when ICE itself relayed; the WSS relay leg has no
// ICE pair and stays bare.
export type TransportRoute =
  | { transport: "direct"; local: IceCandidateType; remote: IceCandidateType }
  | { transport: "relay"; local?: IceCandidateType; remote?: IceCandidateType };

// Browser stats spell the RFC 8445 candidate types; anything else (missing,
// empty or an unrecognized extension) is unknown, not a guess.
export function iceCandidateType(value: string | null | undefined): IceCandidateType {
  switch (value) {
    case "host":
    case "srflx":
    case "prflx":
    case "relay":
      return value;
    default:
      return "unknown";
  }
}

// Classifies one selected pair. Undefined means the pair proves nothing yet:
// a missing/unknown type must be retried, never reported as direct.
export function routeFromSelectedPair(local: IceCandidateType, remote: IceCandidateType): TransportRoute | undefined {
  // Relay on either side is decisive even when the other side is unknown.
  if (local === "relay" || remote === "relay") return { transport: "relay", local, remote };
  if (local === "unknown" || remote === "unknown") return undefined;
  return { transport: "direct", local, remote };
}

export function formatTransportRoute(route: TransportRoute): string {
  if (route.transport === "direct") return `direct (local ${route.local}, remote ${route.remote})`;
  if (route.local === undefined && route.remote === undefined) return "relay";
  return `relay (local ${route.local ?? "unknown"}, remote ${route.remote ?? "unknown"})`;
}
