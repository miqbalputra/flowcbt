import { useMemo } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'
import { api } from '@/lib/api'
import { unwrapList, type Dict } from './types'

/**
 * Pagination cursor yang benar-benar mengakumulasi halaman.
 * `key` harus memuat seluruh filter agar halaman lama tidak tercampur saat
 * pencarian/filter berubah. Signal membatalkan request usang dan placeholderData
 * sengaja tidak dipakai agar pilihan lama tidak dapat dieksekusi pada filter baru.
 * `path` menerima cursor null untuk halaman pertama.
 */
export function useCursorPagination(
  key: readonly unknown[],
  path: (cursor: string | null) => string,
) {
  const query = useInfiniteQuery({
    queryKey: key,
    queryFn: async ({ pageParam, signal }) => unwrapList(await api(path(pageParam), { signal })),
    initialPageParam: null as string | null,
    getNextPageParam: last => last.next ?? undefined,
  })

  const rows = useMemo<Dict[]>(
    () => query.data?.pages.flatMap(page => page.rows) ?? [],
    [query.data],
  )
  const next = query.hasNextPage
    ? query.data?.pages[query.data.pages.length - 1]?.next ?? null
    : null

  return { ...query, rows, next }
}
