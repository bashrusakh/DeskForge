<template>
  <div class="workspace-page">
    <page-header
        :title="T('MyDevices')"
        :subtitle="T('MyDevicesHelp')"
    >
      <template #actions>
        <el-button @click="toExport">{{ T('Export') }}</el-button>
      </template>
    </page-header>
          <el-button type="danger" :disabled="disabled" @click="toBatchRevoke">
            {{ T('RevokeSelectedSessions') }} ({{ selected.length }})
          </el-button>
          <el-button type="danger" :disabled="disabled" @click="toBatchDelete">
            {{ T('DeleteSelected') }}