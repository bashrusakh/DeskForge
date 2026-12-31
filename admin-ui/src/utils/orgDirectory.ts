import type { OrgUser } from '@/types/api'
import {
  loadDirectoryPages,
  type DirectoryPageParams,
  type DirectoryResponse,
} from './directoryRows.ts'

export interface OrgUserDirectoryRequestOptions {
  skipErrorMessage?: boolean
  skipAuthRedirect?: boolean
}

export interface OrgUserDirectoryPageParams extends DirectoryPageParams {
  sort_by: 'username'
  sort_order: 'asc'
}

export type OrgUserDirectoryRow = OrgUser & { id: number }

const DEFAULT_OPTIONS: OrgUserDirectoryRequestOptions = {
  skipErrorMessage: true,
  skipAuthRedirect: true,
}

// Organization user selectors need a stable username order; the shared group
// directory loader is fixed to name ordering. Keep error/auth policy opt-out
// explicit so a failed decorative read never ends the admin session.
export function loadOrgUserDirectoryRows<T extends { id: number } = OrgUserDirectoryRow> (
  fetchPage: (
    params: OrgUserDirectoryPageParams,
    options: OrgUserDirectoryRequestOptions,
  ) => Promise<DirectoryResponse>,
  pageSize = 1000,
  options: OrgUserDirectoryRequestOptions = DEFAULT_OPTIONS,
): Promise<T[]> {
  const requestOptions = { ...options }
  return loadDirectoryPages<T>(
    params => fetchPage({
      page: params.page,
      page_size: params.page_size,
      sort_by: 'username',
      sort_order: 'asc',
    }, requestOptions),
    { pageSize, sortBy: 'username', sortOrder: 'asc' },
  )
}
