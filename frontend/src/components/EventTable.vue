<script setup lang="ts" generic="T extends { id: number }">
import { ref, watch, nextTick, provide, onUnmounted, onActivated, onDeactivated } from 'vue'
import { useScrollStore } from '@/stores/scroll'
import { isTextInput, useFullscreen } from '@/composables/useFullscreen'
import { selectedRowsText } from '@/lib/copy'
import LoadingIndicator from '@/components/LoadingIndicator.vue'
import ErrorDisplay from '@/components/ErrorDisplay.vue'

const props = defineProps<{
  routeName: string
  events: T[]
  loading: boolean
  error: string | null
  hasMore: boolean
  atCap: boolean
  loadHistory: (reset: boolean, wrapMerge?: (mutate: () => void) => void) => void
  reattach: () => void
}>()

const scrollStore = useScrollStore()
const fullscreen = useFullscreen()
const scrollEl = ref<HTMLElement | null>(null)
const isPinned = ref(true)

// Collapse signal: row components watch this and collapse when it increments.
const collapseSignal = ref(0)
provide('collapseSignal', collapseSignal)

function preserveScrollForPrepend(mutate: () => void) {
  const el = scrollEl.value
  if (!el) {
    mutate()
    return
  }
  const prevHeight = el.scrollHeight
  const prevTop = el.scrollTop
  mutate()
  nextTick(() => {
    el.scrollTop = el.scrollHeight - prevHeight + prevTop
  })
}

function scrollToBottom(behavior: ScrollBehavior = 'smooth') {
  const el = scrollEl.value
  if (!el) return
  el.scrollTo({ top: el.scrollHeight, behavior })
  isPinned.value = true
  scrollStore.setPinned(props.routeName, true)
}

// Kept for onDeactivated, which runs once the table has left the page and
// scrollTop reads 0.
let lastScrollTop = 0

function onScroll() {
  const el = scrollEl.value
  if (!el) return
  lastScrollTop = el.scrollTop
  isPinned.value = el.scrollHeight - el.scrollTop - el.clientHeight < 30
  scrollStore.setPinned(props.routeName, isPinned.value)

  // Infinite scroll: load more history when near the top.
  if (el.scrollTop < 200 && props.hasMore && !props.loading) {
    props.loadHistory(false, preserveScrollForPrepend)
  }
}

// On large viewports the initial page may not fill the scroll area, so
// onScroll never fires and infinite scroll stalls. Request another page
// whenever the content is shorter than the viewport and more is available.
function maybeFillViewport() {
  const el = scrollEl.value
  if (!el) return
  if (!props.hasMore || props.loading) return
  // KeepAlive can deactivate this view (e.g. tab switch) while the scroll
  // element stays in the DOM — its clientHeight then collapses to 0 and the
  // height comparison below would loop forever fetching pages for a view the
  // user can't see.
  if (el.clientHeight === 0) return
  if (el.scrollHeight > el.clientHeight) return
  props.loadHistory(false, preserveScrollForPrepend)
}

function jumpToLive() {
  // Trim the scrollback buffer back to MAX_EVENTS before scrolling so the
  // scroll animation doesn't animate over a 20k-row buffer mid-mutation.
  props.reattach()
  nextTick(() => scrollToBottom('instant'))
}

function onKeydown(e: KeyboardEvent) {
  if (e.code !== 'Escape' || isTextInput(document.activeElement)) return
  collapseSignal.value++
  jumpToLive()
}

// Watch scrollEl for resize so a user enlarging the window past the content
// height triggers a fetch instead of stranding hasMore.
let _resizeObserver: ResizeObserver | null = null
watch(scrollEl, (el, _old, onCleanup) => {
  if (!el) return
  _resizeObserver = new ResizeObserver(() => maybeFillViewport())
  _resizeObserver.observe(el)
  onCleanup(() => {
    _resizeObserver?.disconnect()
    _resizeObserver = null
  })
})

// Scroll to bottom whenever events arrive after being empty (initial load or filter reset).
let _prevEventCount = 0
watch(
  () => props.events.length,
  (len) => {
    if (len > 0 && _prevEventCount === 0) {
      isPinned.value = true
      scrollStore.setPinned(props.routeName, true)
      nextTick(() => {
        scrollToBottom('instant')
        maybeFillViewport()
      })
    }
    _prevEventCount = len
  },
)

// Chain additional pages after each load completes if the viewport still
// isn't filled. Loops naturally via the same trigger until hasMore is false.
watch(
  () => props.loading,
  (now, prev) => {
    if (prev && !now) {
      nextTick(() => maybeFillViewport())
    }
  },
)

onUnmounted(() => {
  document.removeEventListener('keydown', onKeydown)
})

// KeepAlive keeps the other feeds mounted. Only the one on screen may react to
// Escape and focus mode, which trim the scrolled-back history.
let onScreen = false

onActivated(() => {
  onScreen = true
  document.addEventListener('keydown', onKeydown)
  if (scrollStore.consumeScrollToBottom(props.routeName)) {
    nextTick(() => scrollToBottom('instant'))
    return
  }
  const saved = scrollStore.getPosition(props.routeName)
  if (!saved) return
  if (saved.isPinned) {
    nextTick(() => scrollToBottom('instant'))
  } else {
    nextTick(() => {
      const el = scrollEl.value
      if (el) {
        el.scrollTop = saved.top
        isPinned.value = false
      }
    })
  }
})

onDeactivated(() => {
  onScreen = false
  document.removeEventListener('keydown', onKeydown)
  if (scrollEl.value) {
    scrollStore.savePosition(props.routeName, lastScrollTop, isPinned.value)
  }
})

// Watch for jump-to-latest triggered from the status bar.
watch(
  () => scrollStore.getJumpSignal(props.routeName),
  () => jumpToLive(),
)

// Snap to the newest entry and re-pin on both fullscreen edges so the user
// lands on live tail instead of wherever they last scrolled to.
watch(
  () => fullscreen.active.value,
  () => {
    if (!onScreen) return
    isPinned.value = true
    scrollStore.setPinned(props.routeName, true)
    nextTick(() => scrollToBottom('auto'))
  },
)

// Handle scroll behavior when events change.
// - Pinned: auto-scroll to bottom.
// - Not pinned: count new arrivals for the jump-to-latest counter. No
//   scroll adjustment needed — under sliding-window scrollback the buffer
//   only grows (SSE appends and loadHistory prepends), and pure appends
//   below the viewport don't move scrollTop. Top trimming happens only on
//   reattach(), which intentionally clamps the user to the bottom.
let _lastTailId = 0
watch(
  () => props.events,
  (evts) => {
    const last = evts[evts.length - 1]
    const tailId = last ? last.id : 0

    if (isPinned.value) {
      _lastTailId = tailId
      nextTick(() => {
        const el = scrollEl.value
        if (el) el.scrollTop = el.scrollHeight
      })
      return
    }

    if (tailId > _lastTailId && _lastTailId > 0) {
      scrollStore.addNewEvents(props.routeName, 1)
    }
    _lastTailId = tailId
  },
  { flush: 'sync' },
)

// Rising-edge re-attach: when isPinned transitions false → true (organic
// scroll-to-bottom), trim the scrollback buffer back to MAX_EVENTS. For
// explicit triggers (jump pill, Esc) we reattach before scrolling so the
// scroll animation runs over the trimmed buffer; this watcher is the safety
// net for organic returns and is a no-op when the buffer is already trim.
watch(isPinned, (now, prev) => {
  if (now && !prev) {
    props.reattach()
  }
})

// Intercept copy to produce clean log lines from selected rows. Bails if a
// nested handler (e.g. an inline-expanded detail panel) already handled it,
// or if the selection isn't wide enough for the helper to format.
function onCopy(e: ClipboardEvent) {
  if (e.defaultPrevented) return
  const el = scrollEl.value
  if (!el) return
  const text = selectedRowsText(el, window.getSelection())
  if (text == null) return
  e.preventDefault()
  e.clipboardData?.setData('text/plain', text)
}
</script>

<template>
  <div class="flex min-h-0 flex-1 flex-col">
    <div class="bg-t-bg-dark relative flex-1 overflow-hidden">
      <LoadingIndicator v-if="loading" />

      <div v-if="error" class="px-4 py-4">
        <ErrorDisplay title="something went wrong" :message="error" />
      </div>

      <div
        v-if="events.length === 0 && !loading && !error"
        class="text-t-fg-dark px-4 py-4 text-center text-xs"
      >
        no events
      </div>

      <div
        v-if="events.length > 0"
        ref="scrollEl"
        role="log"
        aria-live="polite"
        aria-label="Live event stream"
        class="h-full overflow-y-auto [overflow-anchor:none]"
        @scroll="onScroll"
        @copy="onCopy"
      >
        <div
          v-if="atCap"
          class="text-t-yellow border-t-yellow/30 bg-t-yellow/5 mx-2 my-1 rounded border px-3 py-2 text-center text-xs"
        >
          scrollback buffer full ({{ events.length.toLocaleString() }} events) — jump to live to
          investigate further, or use a date filter for older logs
        </div>
        <div v-for="item in events" :key="item.id">
          <slot :item="item" />
        </div>
      </div>
    </div>
  </div>
</template>
