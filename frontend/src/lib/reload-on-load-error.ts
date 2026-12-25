import type { Router } from 'vue-router'

const TRIED = 'taillight-reloaded-for'

/**
 * A deploy removes the old script files, so a tab from before it cannot open a
 * page it has not loaded yet: the click just does nothing. Load the page from
 * the server instead, if it answers, and once per page so that a script that
 * is really broken does not reload forever.
 */
export function reloadOnLoadError(
  router: Router,
  loadPage = (url: string) => window.location.assign(url),
) {
  router.onError(async (_err, to) => {
    if (sessionStorage.getItem(TRIED) === to.fullPath) return
    const res = await fetch('/', { method: 'HEAD' }).catch(() => null)
    if (!res?.ok) return
    sessionStorage.setItem(TRIED, to.fullPath)
    // With the origin in front, a path that starts with // is not another site.
    loadPage(window.location.origin + to.fullPath)
  })
  router.afterEach((_to, _from, failure) => {
    if (!failure) sessionStorage.removeItem(TRIED)
  })
}
