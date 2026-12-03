export interface Page<T> { items: T[]; nextCursor: string | null }
export interface Session { username: string; csrfToken?: string }
export interface ServerInfo { serverId: string; protocolVersion: string | number; version: string }
export interface Device { id: string; label: string; platform: string; status: string; lastSeen?: string; createdAt: string }
export interface Enrollment { id: string; label: string; platform: string; fingerprint: string; expiresAt: string; clientIp: string }
export interface AppRecord { id: string; name: string; latestGeneration?: string | number; status?: string; updatedAt: string }
export interface DoctorCheck { name: string; status: string; detail?: string; remedy?: string }
