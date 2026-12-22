import { ref } from 'vue'

/**
 * Loads the data behind a chart page for a chosen range, again and again. The
 * newest request wins, so a slow reply for a range the user left is dropped.
 * `loading` is set only until a range has data; later refreshes are silent.
 */
export function useRangeLoad<T>(
  load: (params: URLSearchParams) => Promise<T>,
  apply: (data: T) => void,
  errorText: string,
) {
  const range = ref('1h')
  const interval = ref('1m')
  const loading = ref(false)
  const error = ref<string | null>(null)
  let latest = 0
  let loaded = false

  /** Load a range, or refresh it when it is the current one. */
  async function setPreset(r: string, i: string) {
    if (r !== range.value || i !== interval.value) loaded = false
    range.value = r
    interval.value = i
    const id = ++latest
    if (!loaded) loading.value = true
    try {
      const data = await load(new URLSearchParams({ interval: i, range: r }))
      if (id !== latest) return
      apply(data)
      loaded = true
      error.value = null
    } catch (e) {
      if (id === latest) error.value = e instanceof Error ? e.message : errorText
    } finally {
      if (id === latest) loading.value = false
    }
  }

  return { range, interval, loading, error, setPreset }
}
