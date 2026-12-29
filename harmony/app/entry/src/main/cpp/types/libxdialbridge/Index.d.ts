export const create: (version: string, systemVersion: string, deviceType: string) => number;
// Resolves once the core has stopped; only then destroy the system TUN.
export const release: (handle: number) => Promise<void>;
export const network: (handle: number, snapshot: string) => number;
// Resolves with the system TUN parameters derived from the compiled TUN inbound, as JSON:
// {"mtu":number,"addresses":string[],"routes":string[],"dns":string[]}.
export const prepare: (handle: number, request: string) => Promise<string>;
export const start: (handle: number, fd: number) => Promise<void>;
export const traffic: (handle: number) => string;
export const recover: (handle: number, allowRecovery: boolean) => Promise<string>;
export const selectScenario: (handle: number, selection: number, savedProfile?: string) => Promise<void>;
export const validateProfile: (profile: string) => void;
export const document: (profile: string, action: string, input: string, selection: number) => string;
export const probeCountry: (handle: number) => Promise<string>;
export const probeEgress: (handle: number) => Promise<string>;
