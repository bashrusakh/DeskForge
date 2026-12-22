<template>
  <runtime-toggle :can-send="canSend" command="ml" name="MUST_LOGIN"/>
</template>

<script setup lang="ts">
  import RuntimeToggle from './RuntimeToggle.vue'

  defineProps({ canSend: Boolean })
</script>
