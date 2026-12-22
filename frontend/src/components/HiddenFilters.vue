<script setup lang="ts">
import { computed } from 'vue'
import { severityLabels } from '@/lib/constants'

// Removable chips for the filters only a link can set. The filter bars have no
// control for them, so without a chip the feed looks unfiltered.
const props = defineProps<{ filters: Record<string, string> }>()
defineEmits<{ remove: [key: string] }>()

const LABELS = { severity: 'severity', level_exact: 'level', syslogtag: 'tag' }

const chips = computed(() =>
  Object.entries(LABELS).flatMap(([key, label]) => {
    const value = props.filters[key]
    if (!value) return []
    return { key, text: `${label} = ${key === 'severity' ? severityLabels[Number(value)] : value}` }
  }),
)
</script>

<template>
  <button
    v-for="chip in chips"
    :key="chip.key"
    type="button"
    class="bg-t-blue/20 text-t-blue rounded-full px-2 text-xs"
    :aria-label="`Remove filter ${chip.text}`"
    @click.stop="$emit('remove', chip.key)"
  >
    {{ chip.text }} &times;
  </button>
</template>
