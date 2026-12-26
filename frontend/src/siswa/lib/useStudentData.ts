// Hook bersama pengambilan data siswa di atas React Query (EF-02).
// Kunci selalu berawalan ['student', ...] agar invalidasi setelah submit/
// perubahan status konsisten tanpa reload manual.
import { useQuery } from '@tanstack/react-query'

export function useStudentQuery<T>(
  key: readonly unknown[],
  queryFn: () => Promise<T>,
  options: { enabled?: boolean; staleTime?: number } = {},
) {
  return useQuery<T>({
    queryKey: ['student', ...key],
    queryFn,
    enabled: options.enabled ?? true,
    staleTime: options.staleTime ?? 15_000,
    refetchOnWindowFocus: false,
  })
}
