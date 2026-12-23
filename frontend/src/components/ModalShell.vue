<script setup lang="ts">
import { ref, watch } from 'vue'
import { useFocusTrap } from '@/composables/useFocusTrap'

// The frame shared by the admin forms: dimmed page, title bar, scrolling body
// and a footer with save and cancel, unless the footer slot replaces those.
const props = defineProps<{
  open: boolean
  title: string
  saving?: boolean
  saveLabel?: string
  error?: string
}>()
const emit = defineEmits<{ close: []; save: [] }>()

const modalEl = ref<HTMLElement | null>(null)
useFocusTrap(modalEl)

// A drag that starts in the form, such as selecting text, and ends outside it
// also clicks the overlay. Close only on a click that began there.
const pressedOutside = ref(false)

// On window, because a click on plain text in the form moves focus out of it.
function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') emit('close')
}
watch(
  () => props.open,
  (open, _old, onCleanup) => {
    if (!open) return
    window.addEventListener('keydown', onKeydown)
    onCleanup(() => window.removeEventListener('keydown', onKeydown))
  },
  { immediate: true },
)
</script>

<template>
  <Teleport to="body">
    <Transition name="modal">
      <div
        v-if="open"
        class="fixed inset-0 z-50 flex items-start justify-center overflow-y-auto bg-black/50 pt-10 pb-10"
        @mousedown="pressedOutside = $event.target === $event.currentTarget"
        @click.self="pressedOutside && emit('close')"
      >
        <div
          ref="modalEl"
          role="dialog"
          aria-modal="true"
          :aria-label="title"
          class="bg-t-bg-dark border-t-border w-full max-w-2xl rounded border shadow-xl"
        >
          <div class="border-t-border flex items-center justify-between border-b px-5 py-3">
            <h3 class="text-t-fg text-sm font-semibold">{{ title }}</h3>
            <button class="text-t-fg-dark hover:text-t-fg text-xs" @click="emit('close')">
              close
            </button>
          </div>

          <div class="space-y-4 px-5 py-4">
            <slot />
          </div>

          <div class="border-t-border flex flex-wrap items-center gap-3 border-t px-5 py-3">
            <slot name="footer">
              <button
                class="bg-t-bg-highlight text-t-fg hover:brightness-125 border-t-border border px-4 py-2 text-sm transition-all"
                :disabled="saving"
                @click="emit('save')"
              >
                {{ saving ? 'saving...' : saveLabel }}
              </button>
              <button
                class="text-t-fg-dark hover:text-t-fg text-sm transition-colors"
                @click="emit('close')"
              >
                cancel
              </button>
              <span v-if="error" class="text-t-red text-sm">{{ error }}</span>
            </slot>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.modal-enter-active,
.modal-leave-active {
  transition: opacity 0.15s ease;
}

.modal-enter-from,
.modal-leave-to {
  opacity: 0;
}
</style>
