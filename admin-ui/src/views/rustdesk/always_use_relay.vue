<template>
  <runtime-toggle :can-send="canSend" command="aur" name="ALWAYS_USE_RELAY"/>
</template>

<script setup lang="ts">
  import RuntimeToggle from './RuntimeToggle.vue'

  defineProps({ canSend: Boolean })
</script>
