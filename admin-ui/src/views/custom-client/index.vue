<template>
  <div class="custom-client">
    <page-header
        :title="T('BuilderPageTitle')"
        :subtitle="T('BuilderPageHelp')"
        pulse="warning"
    />
    <page-section class="mb-20 new-build" :title="T('NewBuild')" :subtitle="T('BuilderNewBuildHelp')">
      <el-form ref="formRef" :model="form" :rules="rules" :validate-on-rule-change="false" label-position="top" v-loading="submitting">
        <div ref="actionBarRef" class="builder-action-bar" role="region" :aria-label="T('BuilderBuildActions')">
          <div class="builder-action-bar__context">
            <span class="builder-action-bar__preset" :title="selectedPreset?.name || T('BuilderNoPreset')">{{ selectedPreset?.name || T('BuilderNoPreset') }}</span>
            <span v-if="dirty" class="builder-action-bar__dirty">
              <span class="builder-action-bar__dirty-dot" aria-hidden="true"></span>{{ T('BuilderUnsavedChanges') }}
            </span>
          </div>
          <div class="builder-action-bar__status">
            <span id="custom-client-version-status" class="version-status" role="status" aria-live="polite" aria-atomic="true">
              <span v-if="versionsState === 'loading'" class="version-hint version-hint--loading">{{ T('VersionListLoading') }}</span>
              <span v-else-if="versionsState === 'empty'" class="version-hint version-hint--empty">{{ T('VersionListEmpty') }}</span>
              <span v-else-if="versionsState === 'error'" class="version-hint version-hint--error">{{ versionsError || T('VersionListError') }}</span>
              <span v-else-if="versionsState === 'ready'" class="version-hint version-hint--ready">{{ T('BuilderVersionsReady') }}</span>
            </span>
            <span v-if="form.platform && !productionPlatformReady" id="custom-client-platform-status" class="version-hint version-hint--error" role="status">
              {{ T('BuilderPlatformUnavailableShort') }}
            </span>
            <el-button v-if="['error', 'empty'].includes(versionsState)" @click="loadVersions">{{ T('Retry') }}</el-button>
          </div>
          <div class="builder-action-bar__actions">
            <el-button :disabled="submitting || savingPreset || switchingPreset" @click="requestResetForm">{{ T('Reset') }}</el-button>
            <el-button type="primary" @click="submitBuild" :loading="submitting" :disabled="!versionsReady || (!!form.platform && !productionPlatformReady) || submitting || savingPreset || switchingPreset">{{ T('StartBuild') }}</el-button>
          </div>
        </div>
        <el-form-item :label="T('LoadPreset')" class="preset-form-item">
          <el-alert v-if="presetsError" :title="T('BuilderPresetsLoadFailed')" type="warning" :closable="false" />
          <el-button v-if="presetsError" @click="loadPresets">{{ T('Retry') }}</el-button>
          <div class="preset-controls">
            <el-select ref="presetSelectRef" v-model="presetChoice" :disabled="submitting || savingPreset || switchingPreset" class="preset-select" :placeholder="T('BuilderSelectPreset')" clearable @change="onPresetSelect">
              <el-option v-for="p in presets" :key="p.id" :label="p.name + ' (' + p.platform + ')'" :value="p.id">
                <span style="float:left">{{ p.name }} <el-tag size="small" effect="plain" style="margin-left:6px">{{ p.platform }}</el-tag></span>
              </el-option>
            </el-select>
            <div class="preset-actions">
              <div class="preset-action-group preset-action-group--save">
                <el-button type="primary" plain size="small" :loading="savingPreset" :disabled="submitting || switchingPreset" @click="saveCurrentAsPreset">{{ T('SaveAsPreset') }}</el-button>
              </div>
              <div v-if="selectedPreset" class="preset-action-group preset-action-group--danger">
                <el-button type="danger" plain size="small" :aria-label="`${T('Delete')}: ${selectedPreset.name}`" :disabled="submitting || savingPreset || switchingPreset" @click="deletePreset(selectedPreset)">{{ T('Delete') }}</el-button>
              </div>
            </div>
          </div>
        </el-form-item>

        <app-tabs v-model="activeTab" :label="T('NewBuild')">
          <el-tab-pane name="client" :label="tabLabel('client')" :lazy="false">
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionTarget') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('Platform')" :for="fieldInputId('platform')" prop="platform" :error="serverFieldError('platform') || undefined">
                  <!--
                    Windows x64 and Linux x64 are validated end-to-end (GitHub Actions run
                    evidence). Android remains unavailable pending validation. 32-bit Windows
                    and macOS are not supported.
                  -->
                  <el-tooltip :content="requiredMessage('platform')" :disabled="!isFieldInvalid('platform')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-select
                      v-model="form.platform"
                      style="width:100%"
                      :id="fieldInputId('platform')"
                      :aria-required="isRequiredField('platform')"
                      :aria-invalid="isFieldInvalid('platform')"
                      :aria-describedby="isFieldInvalid('platform') ? fieldErrorId('platform') : undefined"
                      :validate-event="false"
                      @change="onPlatformChange"
                    >
                      <el-option :label="T('PlatformWindows')" value="windows" />
                      <el-option :label="T('PlatformLinux')" value="linux" />
                      <el-option :label="T('PlatformAndroidUnavailable')" value="android" disabled />
                    </el-select>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('platform')" aria-live="polite">{{ error }}</span>
                  </template>
                  <!-- The sticky bar carries the single live platform announcement; this full message is static so it is not announced twice, and it stays readable when the bar's short form is not. -->
                  <div v-if="form.platform && !productionPlatformReady" class="version-hint version-hint--error">
                    {{ T('ProductionPlatformUnavailable') }}
                  </div>
                </el-form-item>
                <el-form-item :label="T('Version')" :for="fieldInputId('version')" prop="version" :error="serverFieldError('version') || undefined">
                  <el-tooltip :content="requiredMessage('version')" :disabled="!isFieldInvalid('version')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-select
                      v-model="form.version"
                      style="width:100%"
                      :aria-busy="versionsState === 'loading'"
                      :id="fieldInputId('version')"
                      :aria-required="isRequiredField('version')"
                      :aria-invalid="isFieldInvalid('version')"
                      :aria-describedby="isFieldInvalid('version') ? fieldErrorId('version') : undefined"
                      :validate-event="false"
                      @change="clearFieldError('version')"
                    >
                      <template v-if="versionsState === 'loading'" #prefix>
                        <el-icon class="is-loading" aria-hidden="true"><Loading /></el-icon>
                      </template>
                      <el-option v-for="v in versions" :key="v.version" :label="v.version" :value="v.version" />
                    </el-select>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('version')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('AppName')" :for="fieldInputId('app_name')" prop="app_name" :error="serverFieldError('app_name') || undefined">
                  <el-tooltip :content="requiredMessage('app_name')" :disabled="!isFieldInvalid('app_name')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.app_name"
                      :id="fieldInputId('app_name')"
                      :aria-required="isRequiredField('app_name')"
                      :aria-invalid="isFieldInvalid('app_name')"
                      :aria-describedby="isFieldInvalid('app_name') ? fieldErrorId('app_name') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('app_name')"
                    />
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('app_name')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionLinks') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('CompanyName')" :for="fieldInputId('company_name')" prop="company_name" :error="serverFieldError('company_name') || undefined">
                  <el-input
                    v-model="form.company_name"
                    :id="fieldInputId('company_name')"
                    :aria-invalid="isFieldInvalid('company_name')"
                    :aria-describedby="isFieldInvalid('company_name') ? fieldErrorId('company_name') : undefined"
                    :validate-event="false"
                    @input="clearFieldError('company_name')"
                  />
                  <template #error="{ error }">
                    <span :id="fieldErrorId('company_name')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('CustomUrl')" :for="fieldInputId('download_url')" prop="download_url" :error="serverFieldError('download_url') || undefined">
                  <el-input
                    v-model="form.download_url"
                    :placeholder="T('BuilderDownloadUrlPlaceholder')"
                    :id="fieldInputId('download_url')"
                    :aria-invalid="isFieldInvalid('download_url')"
                    :aria-describedby="isFieldInvalid('download_url') ? fieldErrorId('download_url') : undefined"
                    :validate-event="false"
                    @input="clearFieldError('download_url')"
                  />
                  <template #error="{ error }">
                    <span :id="fieldErrorId('download_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('WebsiteUrl')" :for="fieldInputId('website_url')" prop="website_url" :error="serverFieldError('website_url') || undefined">
                  <el-input
                    v-model="form.website_url"
                    placeholder="https://example.com"
                    clearable
                    :id="fieldInputId('website_url')"
                    :aria-required="isRequiredField('website_url')"
                    :aria-invalid="isFieldInvalid('website_url')"
                    :aria-describedby="isFieldInvalid('website_url') ? fieldErrorId('website_url') : undefined"
                    :validate-event="false"
                    @input="clearFieldError('website_url')"
                  >
                    <template #append>
                      <el-tooltip :content="T('WebsiteUrlHint')" placement="top" :trigger="['hover', 'focus']">
                        <button type="button" class="endpoint-hint-trigger" :aria-label="T('WebsiteUrlHint')">
                          <el-icon aria-hidden="true"><InfoFilled /></el-icon>
                        </button>
                      </el-tooltip>
                    </template>
                  </el-input>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('website_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('PrivacyPolicy')" :for="fieldInputId('privacy_policy_url')" prop="privacy_policy_url" :error="serverFieldError('privacy_policy_url') || undefined">
                  <el-input
                    v-model="form.privacy_policy_url"
                    placeholder="https://example.com/privacy"
                    clearable
                    :id="fieldInputId('privacy_policy_url')"
                    :aria-required="isRequiredField('privacy_policy_url')"
                    :aria-invalid="isFieldInvalid('privacy_policy_url')"
                    :aria-describedby="isFieldInvalid('privacy_policy_url') ? fieldErrorId('privacy_policy_url') : undefined"
                    :validate-event="false"
                    @input="clearFieldError('privacy_policy_url')"
                  >
                    <template #append>
                      <el-tooltip :content="T('PrivacyPolicyHint')" placement="top" :trigger="['hover', 'focus']">
                        <button type="button" class="endpoint-hint-trigger" :aria-label="T('PrivacyPolicyHint')">
                          <el-icon aria-hidden="true"><InfoFilled /></el-icon>
                        </button>
                      </el-tooltip>
                    </template>
                  </el-input>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('privacy_policy_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
              </div>
            </form-section>
          </el-tab-pane>

          <el-tab-pane name="connection" :label="tabLabel('connection')" :lazy="false">
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionEndpoints') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('Host')" :for="fieldInputId('server_ip')" prop="server_ip" :error="serverFieldError('server_ip') || undefined">
                  <el-tooltip :content="requiredMessage('server_ip')" :disabled="!isFieldInvalid('server_ip')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.server_ip"
                      :placeholder="T('HostEndpointPlaceholder')"
                      :id="fieldInputId('server_ip')"
                      :aria-required="isRequiredField('server_ip')"
                      :aria-invalid="isFieldInvalid('server_ip')"
                      :aria-describedby="isFieldInvalid('server_ip') ? fieldErrorId('server_ip') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('server_ip')"
                    >
                      <template #append>
                        <el-tooltip :content="T('HostEndpointHint')" placement="top" :trigger="['hover', 'focus']">
                          <button type="button" class="endpoint-hint-trigger" :aria-label="T('HostEndpointHint')">
                            <el-icon aria-hidden="true"><InfoFilled /></el-icon>
                          </button>
                        </el-tooltip>
                        <el-tooltip :content="T('CustomClientLocalIpHint')" placement="top" :trigger="['hover', 'focus']">
                          <button
                            type="button"
                            class="endpoint-hint-trigger endpoint-hint-trigger--action"
                            :aria-label="T('CustomClientLocalIpHint')"
                            @click="openLocalAddressPicker('server_ip')"
                          >
                            <el-icon aria-hidden="true"><Location /></el-icon>
                          </button>
                        </el-tooltip>
                      </template>
                    </el-input>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('server_ip')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('Key')" :for="fieldInputId('key')" prop="key" :error="serverFieldError('key') || undefined">
                  <el-tooltip :content="requiredMessage('key')" :disabled="!isFieldInvalid('key')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.key"
                      :placeholder="T('ConfigPublicKey')"
                      :id="fieldInputId('key')"
                      :aria-required="isRequiredField('key')"
                      :aria-invalid="isFieldInvalid('key')"
                      :aria-describedby="isFieldInvalid('key') ? fieldErrorId('key') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('key')"
                    >
                      <template #append>
                        <el-tooltip :content="T('CustomClientUseServerKey')" placement="top" :trigger="['hover', 'focus']">
                          <button
                            v-if="serverConfigDefaults.key"
                            type="button"
                            class="endpoint-hint-trigger endpoint-hint-trigger--action"
                            :aria-label="T('CustomClientUseServerKey')"
                            @click="useServerKey"
                          >
                            <el-icon aria-hidden="true"><Key /></el-icon>
                          </button>
                        </el-tooltip>
                      </template>
                    </el-input>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('key')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('ApiServer')" :for="fieldInputId('api_server')" prop="api_server" :error="serverFieldError('api_server') || undefined">
                  <el-tooltip :content="requiredMessage('api_server')" :disabled="!isFieldInvalid('api_server')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.api_server"
                      placeholder="https://your-server:21114"
                      :id="fieldInputId('api_server')"
                      :aria-required="isRequiredField('api_server')"
                      :aria-invalid="isFieldInvalid('api_server')"
                      :aria-describedby="isFieldInvalid('api_server') ? fieldErrorId('api_server') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('api_server')"
                    >
                      <template #append>
                        <el-tooltip :content="T('CustomClientLocalIpHint')" placement="top" :trigger="['hover', 'focus']">
                          <button
                            type="button"
                            class="endpoint-hint-trigger endpoint-hint-trigger--action"
                            :aria-label="T('CustomClientLocalIpHint')"
                            @click="openLocalAddressPicker('api_server')"
                          >
                            <el-icon aria-hidden="true"><Location /></el-icon>
                          </button>
                        </el-tooltip>
                      </template>
                    </el-input>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('api_server')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('RelayServer')" :for="fieldInputId('relay_server')" prop="relay_server" :error="serverFieldError('relay_server') || undefined">
                  <el-tooltip :content="requiredMessage('relay_server')" :disabled="!isFieldInvalid('relay_server')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.relay_server"
                      :placeholder="T('RelayEndpointPlaceholder')"
                      :id="fieldInputId('relay_server')"
                      :aria-required="isRequiredField('relay_server')"
                      :aria-invalid="isFieldInvalid('relay_server')"
                      :aria-describedby="isFieldInvalid('relay_server') ? fieldErrorId('relay_server') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('relay_server')"
                    >
                      <template #append>
                        <el-tooltip :content="T('RelayEndpointHint')" placement="top" :trigger="['hover', 'focus']">
                          <button type="button" class="endpoint-hint-trigger" :aria-label="T('RelayEndpointHint')">
                            <el-icon aria-hidden="true"><InfoFilled /></el-icon>
                          </button>
                        </el-tooltip>
                        <el-tooltip :content="T('CustomClientLocalIpHint')" placement="top" :trigger="['hover', 'focus']">
                          <button
                            type="button"
                            class="endpoint-hint-trigger endpoint-hint-trigger--action"
                            :aria-label="T('CustomClientLocalIpHint')"
                            @click="openLocalAddressPicker('relay_server')"
                          >
                            <el-icon aria-hidden="true"><Location /></el-icon>
                          </button>
                        </el-tooltip>
                      </template>
                    </el-input>
                  </el-tooltip>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('relay_server')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
              </div>
            </form-section>
          </el-tab-pane>

          <el-tab-pane name="security" :label="tabLabel('security')" :lazy="false">
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionApproval') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('PasswordApproveMode')" :for="fieldInputId('pass_approve_mode')" prop="pass_approve_mode" :error="serverFieldError('pass_approve_mode') || undefined">
                  <el-select
                    v-model="form.pass_approve_mode"
                    style="width:100%"
                    :id="fieldInputId('pass_approve_mode')"
                    :aria-required="isRequiredField('pass_approve_mode')"
                    :aria-invalid="isFieldInvalid('pass_approve_mode')"
                    :aria-describedby="isFieldInvalid('pass_approve_mode') ? fieldErrorId('pass_approve_mode') : undefined"
                    :validate-event="false"
                    @change="onApproveModeChange"
                  >
                    <el-option :label="T('Password')" value="password" />
                    <el-option :label="T('Click')" value="click" />
                    <el-option :label="T('PasswordAndClick')" value="password-click" />
                  </el-select>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('pass_approve_mode')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item class="builder-field--full" :label="T('PermanentPassword')" :for="fieldInputId('permanent_password')" prop="permanent_password" :error="serverFieldError('permanent_password') || undefined">
                  <el-tooltip :content="requiredMessage('permanent_password')" :disabled="!isFieldInvalid('permanent_password')" placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
                    <el-input
                      v-model="form.permanent_password"
                      :type="showPermanentPassword ? 'text' : 'password'"
                      :id="fieldInputId('permanent_password')"
                      :aria-required="isRequiredField('permanent_password')"
                      :aria-invalid="isFieldInvalid('permanent_password')"
                      :aria-describedby="isFieldInvalid('permanent_password') ? fieldErrorId('permanent_password') : undefined"
                      :validate-event="false"
                      @input="clearFieldError('permanent_password')"
                    >
                      <template #append>
                        <button
                          type="button"
                          class="secret-toggle"
                          :aria-label="T(showPermanentPassword ? 'HidePassword' : 'ShowPassword')"
                          :aria-pressed="showPermanentPassword"
                          @click="showPermanentPassword = !showPermanentPassword"
                        >
                          {{ T(showPermanentPassword ? 'HidePassword' : 'ShowPassword') }}
                        </button>
                      </template>
                    </el-input>
                  </el-tooltip>
                  <el-button
                    v-if="selectedPreset?.has_permanent_password === true"
                    type="warning"
                    link
                    size="small"
                    class="clear-saved-password"
                    @click="clearSavedPresetPassword"
                  >
                    {{ T('ClearSavedPassword') }}
                  </el-button>
                  <template #error="{ error }">
                    <span :id="fieldErrorId('permanent_password')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item :label="T('Direction')" :for="fieldInputId('direction')">
                  <div class="builder-control-with-hint">
                    <el-select v-model="form.direction" :id="fieldInputId('direction')">
                      <el-option :label="T('IncomingOnly')" value="incoming" />
                      <el-option :label="T('OutgoingOnly')" value="outgoing" />
                      <el-option :label="T('Bidirectional')" value="both" />
                    </el-select>
                    <info-hint :label="T('Direction')">{{ T('DirectionHint') }}</info-hint>
                  </div>
                </el-form-item>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionConnectionPolicy') }}</h2>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('DenyLan') }}</span>
                  <el-switch :aria-label="T('DenyLan')" :active-value="true" :inactive-value="false" v-model="form.deny_lan" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('EnableDirectIP') }}</span>
                  <el-switch :aria-label="T('EnableDirectIP')" :active-value="true" :inactive-value="false" v-model="form.enable_direct_ip" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('AutoClose') }}</span>
                  <el-switch :aria-label="T('AutoClose')" :active-value="true" :inactive-value="false" v-model="form.auto_close" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('HideConnectionManagement') }}
                    <info-hint :label="T('HideConnectionManagement')">{{ T('HideConnectionManagementHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('HideConnectionManagement')" :active-value="true" :inactive-value="false" v-model="form.hide_cm" @change="onHideConnectionManagementChange" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('Permissions') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('PermissionType')" :for="fieldInputId('permissions_type')">
                  <el-select v-model="form.permissions_type" :id="fieldInputId('permissions_type')" style="width:100%">
                    <el-option :label="T('Custom')" value="custom" />
                    <el-option :label="T('FullAccess')" value="full" />
                    <el-option :label="T('ScreenShare')" value="view" />
                  </el-select>
                </el-form-item>
              </div>
              <div v-if="form.permissions_type === 'custom'" class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Keyboard') }}</span>
                  <el-switch :aria-label="T('Keyboard')" :active-value="true" :inactive-value="false" v-model="form.enable_keyboard" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Clipboard') }}</span>
                  <el-switch :aria-label="T('Clipboard')" :active-value="true" :inactive-value="false" v-model="form.enable_clipboard" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('FileTransfer') }}</span>
                  <el-switch :aria-label="T('FileTransfer')" :active-value="true" :inactive-value="false" v-model="form.enable_file_transfer" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Audio') }}</span>
                  <el-switch :aria-label="T('Audio')" :active-value="true" :inactive-value="false" v-model="form.enable_audio" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('TCPTunneling') }}</span>
                  <el-switch :aria-label="T('TCPTunneling')" :active-value="true" :inactive-value="false" v-model="form.enable_tcp" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('RemoteRestart') }}</span>
                  <el-switch :aria-label="T('RemoteRestart')" :active-value="true" :inactive-value="false" v-model="form.enable_remote_restart" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Recording') }}</span>
                  <el-switch :aria-label="T('Recording')" :active-value="true" :inactive-value="false" v-model="form.enable_recording" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BlockingInput') }}</span>
                  <el-switch :aria-label="T('BlockingInput')" :active-value="true" :inactive-value="false" v-model="form.enable_blocking_input" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('RemoteModification') }}</span>
                  <el-switch :aria-label="T('RemoteModification')" :active-value="true" :inactive-value="false" v-model="form.enable_remote_modi" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Printer') }}</span>
                  <el-switch :aria-label="T('Printer')" :active-value="true" :inactive-value="false" v-model="form.enable_printer" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Camera') }}</span>
                  <el-switch :aria-label="T('Camera')" :active-value="true" :inactive-value="false" v-model="form.enable_camera" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('Terminal') }}</span>
                  <el-switch :aria-label="T('Terminal')" :active-value="true" :inactive-value="false" v-model="form.enable_terminal" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <div>
                  <h3 class="builder-subgroup-title">{{ T('BuilderSectionTransferDirection') }}</h3>
                  <p class="builder-subgroup-hint">{{ T('BuilderTransferDirectionHint') }}</p>
                </div>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderOneWayClipboardRedirection') }}
                    <info-hint :label="T('BuilderOneWayClipboardRedirection')">{{ T('BuilderOneWayClipboardRedirectionHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderOneWayClipboardRedirection')" :active-value="true" :inactive-value="false" v-model="form.one_way_clipboard_redirection" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderOneWayFileTransfer') }}
                    <info-hint :label="T('BuilderOneWayFileTransfer')">{{ T('BuilderOneWayFileTransferHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderOneWayFileTransfer')" :active-value="true" :inactive-value="false" v-model="form.one_way_file_transfer" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionAccessRestrictions') }}</h2>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderAllowLogonScreenPassword') }}
                    <info-hint :label="T('BuilderAllowLogonScreenPassword')">{{ T('BuilderAllowLogonScreenPasswordHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderAllowLogonScreenPassword')" :active-value="true" :inactive-value="false" v-model="form.allow_logon_screen_password" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderDisableChangeId') }}
                    <info-hint :label="T('BuilderDisableChangeId')">{{ T('BuilderDisableChangeIdHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderDisableChangeId')" :active-value="true" :inactive-value="false" v-model="form.disable_change_id" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderDisableChangePermanentPassword') }}
                    <info-hint :label="T('BuilderDisableChangePermanentPassword')">{{ T('BuilderDisableChangePermanentPasswordHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderDisableChangePermanentPassword')" :active-value="true" :inactive-value="false" v-model="form.disable_change_permanent_password" />
                </div>
              </div>
            </form-section>
          </el-tab-pane>

          <el-tab-pane name="interface" :label="tabLabel('interface')" :lazy="false">
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionAppearance') }}</h2>
              </template>
              <div class="builder-fields">
                <el-form-item :label="T('Theme')" :for="fieldInputId('theme')">
                  <el-select v-model="form.theme" :id="fieldInputId('theme')" style="width:100%">
                    <el-option :label="T('Light')" value="light" />
                    <el-option :label="T('Dark')" value="dark" />
                    <el-option :label="T('FollowSystem')" value="system" />
                  </el-select>
                </el-form-item>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('RemoveWallpaper') }}</span>
                  <el-switch :aria-label="T('RemoveWallpaper')" :active-value="true" :inactive-value="false" v-model="form.remove_wallpaper" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionMainWindow') }}</h2>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHidePoweredBy') }}</span>
                  <el-switch :aria-label="T('BuilderHidePoweredBy')" :active-value="true" :inactive-value="false" v-model="form.hide_powered_by" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideHelpCards') }}</span>
                  <el-switch :aria-label="T('BuilderHideHelpCards')" :active-value="true" :inactive-value="false" v-model="form.hide_help_cards" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideUsernameOnCard') }}</span>
                  <el-switch :aria-label="T('BuilderHideUsernameOnCard')" :active-value="true" :inactive-value="false" v-model="form.hide_username_on_card" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderMainWindowAlwaysOnTop') }}
                    <info-hint :label="T('BuilderMainWindowAlwaysOnTop')">{{ T('BuilderMainWindowAlwaysOnTopHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderMainWindowAlwaysOnTop')" :active-value="true" :inactive-value="false" v-model="form.main_window_always_on_top" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <div class="builder-section-heading">
                  <h2 class="builder-section-title">{{ T('BuilderGroupSettingsAccess') }}</h2>
                  <info-hint :label="T('BuilderGroupSettingsAccess')">{{ T('BuilderSettingsAccessHint') }}</info-hint>
                </div>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideAccountPasswordLogin') }}</span>
                  <el-switch :aria-label="T('BuilderHideAccountPasswordLogin')" :active-value="true" :inactive-value="false" v-model="form.hide_account_password_login" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideGeneralSettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideGeneralSettings')" :active-value="true" :inactive-value="false" v-model="form.hide_general_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideSecuritySettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideSecuritySettings')" :active-value="true" :inactive-value="false" v-model="form.hide_security_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideNetworkSettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideNetworkSettings')" :active-value="true" :inactive-value="false" v-model="form.hide_network_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideServerSettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideServerSettings')" :active-value="true" :inactive-value="false" v-model="form.hide_server_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideProxySettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideProxySettings')" :active-value="true" :inactive-value="false" v-model="form.hide_proxy_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideRemotePrinterSettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideRemotePrinterSettings')" :active-value="true" :inactive-value="false" v-model="form.hide_remote_printer_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">{{ T('BuilderHideWebsocketSettings') }}</span>
                  <el-switch :aria-label="T('BuilderHideWebsocketSettings')" :active-value="true" :inactive-value="false" v-model="form.hide_websocket_settings" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('BuilderHideStopService') }}
                    <info-hint :label="T('BuilderHideStopService')">{{ T('BuilderHideStopServiceHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('BuilderHideStopService')" :active-value="true" :inactive-value="false" v-model="form.hide_stop_service" />
                </div>
              </div>
            </form-section>
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionAdvanced') }}</h2>
              </template>
              <div class="builder-fields">
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('CycleMonitor') }}
                    <info-hint :label="T('CycleMonitor')">{{ T('BuilderCycleMonitorHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('CycleMonitor')" :active-value="true" :inactive-value="false" v-model="form.cycle_monitor" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('XOffline') }}
                    <info-hint :label="T('XOffline')">{{ T('BuilderXOfflineHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('XOffline')" :active-value="true" :inactive-value="false" v-model="form.x_offline" />
                </div>
                <div class="builder-setting-row">
                  <span class="builder-setting-row__label">
                    {{ T('RemoveNewVersionNotif') }}
                    <info-hint :label="T('RemoveNewVersionNotif')">{{ T('BuilderUpdateNotificationHint') }}</info-hint>
                  </span>
                  <el-switch :aria-label="T('RemoveNewVersionNotif')" :active-value="true" :inactive-value="false" v-model="form.remove_new_version_notif" />
                </div>
                <el-form-item :label="T('AndroidAppId')" :for="fieldInputId('android_app_id')">
                  <div class="builder-control-with-hint">
                    <el-input v-model="form.android_app_id" :id="fieldInputId('android_app_id')" placeholder="com.carriez.flutter_hbb" />
                    <info-hint :label="T('AndroidAppId')">{{ T('BuilderAndroidAppIdHint') }}</info-hint>
                  </div>
                </el-form-item>
              </div>
            </form-section>
          </el-tab-pane>

          <el-tab-pane name="branding" :label="tabLabel('branding')" :lazy="false">
            <form-section>
              <template #header>
                <h2 class="builder-section-title">{{ T('BuilderSectionImages') }}</h2>
              </template>
              <p class="branding-mechanics-note">{{ T('BrandingImagesMechanicsNote') }}</p>
              <el-alert
                v-if="publicApiServerMissing"
                type="warning"
                :closable="false"
                :title="T('BrandingPublicOriginMissingTitle')"
                class="branding-public-origin-alert"
              >
                {{ T('BrandingPublicOriginMissing') }}
              </el-alert>
              <div class="builder-fields">
                <el-form-item class="builder-field--full builder-field--image" :label="T('AppIcon')" :for="fieldInputId('app_icon_url')" prop="app_icon_url" :error="serverFieldError('app_icon_url') || undefined">
                  <image-attach-field
                    v-model="form.app_icon_url"
                    :input-id="fieldInputId('app_icon_url')"
                    :required="isRequiredField('app_icon_url')"
                    :invalid="isFieldInvalid('app_icon_url')"
                    :described-by="isFieldInvalid('app_icon_url') ? fieldErrorId('app_icon_url') : undefined"
                    :upload-request="(opts: { file?: File } | null | undefined) => uploadImage(opts, 'app_icon_url')"
                    :file-button-label="T('ImageAttachFileButton')"
                    :link-placeholder="T('ImageAttachLinkPlaceholder')"
                    :clear-label="T('ImageAttachClear')"
                    :preview-empty-label="T('ImageAttachPreviewEmpty')"
                    :unavailable-label="T('ImageUnavailable')"
                    :unavailable-details="T('ImageUnavailableDetails')"
                    :range-hint="T('ImageRangeIcon')"
                    :note-text="T('ImageFieldNoteIcon')"
                    @input="clearFieldError('app_icon_url')"
                  />
                  <template #error="{ error }">
                    <span :id="fieldErrorId('app_icon_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item class="builder-field--full builder-field--image" :label="T('AppLogo')" :for="fieldInputId('app_logo_url')" prop="app_logo_url" :error="serverFieldError('app_logo_url') || undefined">
                  <image-attach-field
                    v-model="form.app_logo_url"
                    :input-id="fieldInputId('app_logo_url')"
                    :required="isRequiredField('app_logo_url')"
                    :invalid="isFieldInvalid('app_logo_url')"
                    :described-by="isFieldInvalid('app_logo_url') ? fieldErrorId('app_logo_url') : undefined"
                    :upload-request="(opts: { file?: File } | null | undefined) => uploadImage(opts, 'app_logo_url')"
                    :file-button-label="T('ImageAttachFileButton')"
                    :link-placeholder="T('ImageAttachLinkPlaceholder')"
                    :clear-label="T('ImageAttachClear')"
                    :preview-empty-label="T('ImageAttachPreviewEmpty')"
                    :unavailable-label="T('ImageUnavailable')"
                    :unavailable-details="T('ImageUnavailableDetails')"
                    :range-hint="T('ImageRangeLogo')"
                    :note-text="T('ImageFieldNoteLogo')"
                    @input="clearFieldError('app_logo_url')"
                  />
                  <template #error="{ error }">
                    <span :id="fieldErrorId('app_logo_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
                <el-form-item class="builder-field--full builder-field--image" :label="T('PrivacyScreen')" :for="fieldInputId('privacy_screen_url')" prop="privacy_screen_url" :error="serverFieldError('privacy_screen_url') || undefined">
                  <image-attach-field
                    v-model="form.privacy_screen_url"
                    :input-id="fieldInputId('privacy_screen_url')"
                    :required="isRequiredField('privacy_screen_url')"
                    :invalid="isFieldInvalid('privacy_screen_url')"
                    :described-by="isFieldInvalid('privacy_screen_url') ? fieldErrorId('privacy_screen_url') : undefined"
                    :upload-request="(opts: { file?: File } | null | undefined) => uploadImage(opts, 'privacy_screen_url')"
                    :file-button-label="T('ImageAttachFileButton')"
                    :link-placeholder="T('ImageAttachLinkPlaceholder')"
                    :clear-label="T('ImageAttachClear')"
                    :preview-empty-label="T('ImageAttachPreviewEmpty')"
                    :unavailable-label="T('ImageUnavailable')"
                    :unavailable-details="T('ImageUnavailableDetails')"
                    :range-hint="T('ImageRangeScreen')"
                    :note-text="T('ImageFieldNoteScreen')"
                    @input="clearFieldError('privacy_screen_url')"
                  />
                  <template #error="{ error }">
                    <span :id="fieldErrorId('privacy_screen_url')" aria-live="polite">{{ error }}</span>
                  </template>
                </el-form-item>
              </div>
            </form-section>
          </el-tab-pane>
        </app-tabs>
      </el-form>
    </page-section>

    <page-section class="build-history" :title="T('BuildHistory')" :subtitle="buildHistoryError || loading ? '—' : T('RecordCount', { count: total })">
      <data-table
          :data="loading ? [] : builds"
          :loading="loading"
          :error="buildHistoryError"
          @retry="loadBuilds()"
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          @sort-change="changeBuildSort"
          row-key="id"
          :columns="[
            { prop: 'id', label: 'ID', type: 'text' },
            { label: T('Platform'), prop: 'platform', type: 'text' },
            { label: T('Version'), prop: 'version', type: 'text' },
            { label: T('AppName'), prop: 'app_name', type: 'text' },
            { label: T('PresetTemplate'), minWidth: 140, slot: 'preset' },
            { label: T('BuildStatus'), type: 'status', slot: 'status' },
            { label: T('CreatedAt'), prop: 'created_at', type: 'date', sortable: 'custom', sortOrders: ['ascending', 'descending'] },
            { label: T('Actions'), type: 'actions', slot: 'actions' }
          ]"
      >
        <template #preset="{ row }">
          <span>{{ row.preset_name || '—' }}</span>
        </template>
        <template #status="{ row }">
          <el-popover v-if="row.build_log" placement="top" trigger="click" :width="480" popper-class="build-log-popover">
            <template #default>
              <pre style="margin:0;max-width:480px;max-height:300px;overflow:auto;white-space:pre-wrap;word-break:break-word;font-size:12px;line-height:1.4">{{ row.build_log }}</pre>
            </template>
            <template #reference>
              <button
                type="button"
                class="build-status-trigger"
                aria-haspopup="dialog"
                 :aria-label="`${T('ViewBuildLog')}: #${row.id} — ${row.app_name || ''} — ${T(statusLabel(row.status))}`"
              >
                <el-tag :class="['build-status-tag', `build-status-tag--${statusType(row.status)}`]" :type="statusType(row.status)" size="small">{{ T(statusLabel(row.status)) }}</el-tag>
              </button>
            </template>
          </el-popover>
          <el-tag v-else :class="['build-status-tag', `build-status-tag--${statusType(row.status)}`]" :type="statusType(row.status)" size="small">{{ T(statusLabel(row.status)) }}</el-tag>
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            { id: 'download', label: T('Download'), run: () => downloadBuild(row), visible: row.status === 'done', disabled: downloadingBuildId !== null && downloadingBuildId !== row.id, loading: downloadingBuildId === row.id },
            { id: 'delete', label: T('Delete'), run: () => deleteBuild(row), danger: true }
          ]" />
        </template>
      </data-table>
      <p class="build-history-status" role="status" aria-live="polite" aria-atomic="true">{{ buildHistoryStatus }}</p>
      <template #footer>
        <el-pagination background
                       layout="prev, pager, next, sizes, jumper"
                       :page-sizes="[10,20,50,100]"
                       v-model:page-size="pageSize"
                       v-model:current-page="page"
                       :total="total" />
      </template>
    </page-section>

    <el-dialog
      v-model="localAddressPicker.visible"
      :title="T('CustomClientLocalIpTitle')"
      width="min(560px, calc(100vw - 32px))"
      append-to-body
      :close-on-click-modal="false"
      @close="closeLocalAddressPicker"
    >
      <p class="local-address-note">{{ T('CustomClientLocalIpNote') }}</p>
      <div v-if="localAddressPicker.loading" class="local-address-status" aria-busy="true">
        <el-icon class="is-loading" aria-hidden="true"><Loading /></el-icon>
      </div>
      <el-alert
        v-else-if="localAddressPicker.error"
        :title="localAddressPicker.error"
        type="warning"
        :closable="false"
      />
      <p v-else-if="!localAddressPicker.addresses.length" class="local-address-status" role="status">
        {{ T('CustomClientLocalIpEmpty') }}
      </p>
      <ul v-else class="local-address-list">
        <li v-for="candidate in localAddressPicker.addresses" :key="`${candidate.interface}:${candidate.address}`">
          <button
            type="button"
            class="local-address-option"
            :aria-label="`${T('CustomClientLocalIpUse')}: ${candidate.address}`"
            @click="useLocalAddress(candidate)"
          >
            <span class="local-address-option__value">{{ candidate.address }}</span>
            <span class="local-address-option__source">
              {{ candidate.interface }} · {{ T('CustomClientLocalIpSource') }} · {{ candidate.family === 'ipv4' ? T('CustomClientLocalIpIpv4') : T('CustomClientLocalIpIpv6') }}
            </span>
          </button>
        </li>
      </ul>
    </el-dialog>
  </div>
</template>

<script lang="ts">
import { defineComponent, ref, reactive, computed, nextTick, onMounted, onUnmounted, watch } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { useUnsavedChanges } from '@/composables/useUnsavedChanges'
import { preparePresetDraft, builderDraftSnapshot, builderDraftEqual, type BuilderDraft } from './builderDraft.ts'
import { BUILDER_TABS, FIELD_TAB, type BuilderTabName } from './builderTabs.ts'
import {
  customBuildList as list,
  customBuildCreate as create,
  customBuildRemove as remove,
  customBuildDownload as download,
  customBuildVersions as getVersions,
  customPresetList as listPresets,
  customPresetCreate as createPreset,
  customPresetRemove as removePreset,
  allConfig as fetchConfig,
  serverAddresses as fetchServerAddresses,
  uploadFile,
  isAdminApiError,
} from '@/api/client'
import { ElMessage, ElMessageBox, type FormInstance } from 'element-plus'
import { T } from '@/utils/i18n'
import { downBlob } from '@/utils/file'
import { InfoFilled, Key, Loading, Location } from '@element-plus/icons-vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DataTable from '@/components/ui/DataTable.vue'
import RowActions from '@/components/ui/RowActions.vue'
import ImageAttachField from '@/components/ui/ImageAttachField.vue'
import AppTabs from '@/components/ui/AppTabs.vue'
import FormSection from '@/components/ui/FormSection.vue'
import InfoHint from '@/components/ui/InfoHint.vue'

// Версии загружаются с API (GET /admin/custom_build/versions) при монтировании.
// Список формируется из GitHub-релизов форка с тегами offline-assets-*.
// Состояние загрузки выражено через versionsState: 'loading' | 'ready' | 'empty' | 'error'.
// Никаких фолбэков: при 'empty'/'error' старт билда блокируется, а preset
// сохраняет только явно сохранённые version/app_name значения.

interface ApiFailure {
  code?: number
  message?: string
  name?: string
  data?: { message?: string; fields?: FieldReason[] }
  response?: { data?: { message?: string; data?: { message?: string; fields?: FieldReason[] } } }
  request?: unknown
  interceptorHandled?: boolean
}

interface FieldReason {
  field: string
  code: string
}

type BuildRow = {
  id?: number
  app_name?: string
  status?: string
}

type PresetRow = {
  id?: number
  name?: string
  platform?: string
  has_permanent_password?: boolean
}

type VersionRow = {
  version: string
}

type LocalAddressCandidate = {
  interface?: string
  address?: string
  family?: string
}

interface SubmittedSnapshot {
  platform?: unknown
  hide_cm?: unknown
  presetId: number | null
  values: Record<string, unknown>
}

const extractApiError = (error: ApiFailure | null | undefined, fallbackKey: string) => {
  const envelopes = [error?.response?.data, Number.isInteger(error?.code) ? error : null]
  for (const envelope of envelopes) {
    const messages = [envelope?.message, envelope?.data?.message]
    const message = messages.find(value => typeof value === 'string' && value.trim())
    if (message) return message.trim()
  }
  return T(fallbackKey)
}

export default defineComponent({
  name: 'CustomClientBuilds',
  components: { PageHeader, PageSection, DataTable, RowActions, ImageAttachField, AppTabs, FormSection, InfoHint, InfoFilled, Key, Loading, Location },
  setup () {
    const formRef = ref<FormInstance | null>(null)
    const actionBarRef = ref<HTMLElement | null>(null)
    const activeTab = ref<BuilderTabName>('client')
    const showPermanentPassword = ref(false)
    const FORM_DEFAULTS = {
      platform: '',
      version: '',
      app_name: '',
      server_ip: '',
      key: '',
      api_server: '',
      relay_server: '',
      company_name: '',
      download_url: '',
      website_url: '',
      privacy_policy_url: '',
      direction: 'both',
      pass_approve_mode: 'password-click',
      permanent_password: '',
      deny_lan: false,
      enable_direct_ip: false,
      auto_close: false,
      hide_cm: false,
      theme: 'system',
      remove_wallpaper: true,
      permissions_type: 'custom',
      enable_keyboard: true,
      enable_clipboard: true,
      enable_file_transfer: true,
      enable_audio: true,
      enable_tcp: true,
      enable_remote_restart: true,
      enable_recording: true,
      enable_blocking_input: true,
      enable_remote_modi: false,
      enable_printer: true,
      enable_camera: true,
      enable_terminal: true,
      cycle_monitor: false,
      x_offline: false,
      remove_new_version_notif: false,
      android_app_id: '',
      app_icon_url: '',
      app_logo_url: '',
      privacy_screen_url: '',
      hide_powered_by: false,
      hide_help_cards: false,
      hide_username_on_card: false,
      main_window_always_on_top: false,
      hide_account_password_login: false,
      hide_general_settings: false,
      hide_security_settings: false,
      hide_network_settings: false,
      hide_server_settings: false,
      hide_proxy_settings: false,
      hide_remote_printer_settings: false,
      hide_websocket_settings: false,
      hide_stop_service: false,
      one_way_clipboard_redirection: false,
      one_way_file_transfer: false,
      allow_logon_screen_password: false,
      disable_change_id: false,
      disable_change_permanent_password: false,
    }
    // Shared preset/submit loops index the form by field name; the explicit
    // fields keep their precise string/boolean types in template bindings.
    type BuilderForm = typeof FORM_DEFAULTS & Record<string, string | boolean>
    const form = reactive<BuilderForm>({ ...FORM_DEFAULTS })
    const explicitPresetFields = ref(new Set<string>())
    const serverConfigDefaults = reactive<Record<string, string>>({
      server_ip: '',
      key: '',
      api_server: '',
      relay_server: '',
    })
    const presetPasswordClearIntent = ref(false)

    const requiredFieldNames = ['platform', 'version', 'app_name', 'server_ip', 'key', 'api_server', 'relay_server', 'permanent_password']
    const requiredMessageKeys: Record<string, string> = {
      platform: 'CustomClientPlatformRequired',
      version: 'CustomClientVersionRequired',
      app_name: 'CustomClientAppNameRequired',
      server_ip: 'CustomClientHostRequired',
      key: 'CustomClientKeyRequired',
      api_server: 'CustomClientApiServerRequired',
      relay_server: 'CustomClientRelayServerRequired',
      permanent_password: 'CustomClientPermanentPasswordRequired',
    }
    const invalidFields = ref<Record<string, string[]>>({})
    // Per-field validation messages owned by the server. Populated only from the
    // create response (data.fields) so the form never re-derives IPv4/IPv6/host/
    // URL/key format truth locally.
    const serverFieldErrors = ref<Record<string, string>>({})
    const requiredMessage = (field: string) => T(requiredMessageKeys[field])
    // Required policy mirrors the authoritative server contract:
    //   ValidateCustomBuildInput (api/service/custom_build_spec.go) requires
    //   platform/app_name/version on every platform and server_ip/key/api_server/
    //   relay_server for Windows. This form's only submit action also dispatches
    //   the build, and dispatch (RequireDispatchPublicKey) requires a non-empty
    //   key on every platform, so key is required here for all platforms rather
    //   than Windows only. permanent_password is required whenever hide_cm is
    //   set (BuildSpec/ValidateCustomBuildInput).
    const requiredFieldSet = computed(() => {
      const fields = new Set(['platform', 'version', 'app_name', 'key'])
      if (form.platform === 'windows') {
        for (const field of ['server_ip', 'api_server', 'relay_server']) {
          fields.add(field)
        }
      }
      if (form.hide_cm) fields.add('permanent_password')
      return fields
    })
    const isRequiredField = (field: string) => requiredFieldSet.value.has(field)
    const fieldErrorId = (field: string) => `custom-client-${field}-error`
    const requiredRule = (field: string) => ({
      required: true,
      whitespace: true,
      message: requiredMessage(field),
      trigger: ['blur', 'change'],
    })

    // Format truth lives on the server. The create response returns
    // machine-readable per-field reasons (data.fields) derived from the
    // authoritative Go validators — ValidateCustomBuildInput / validateBuildSpec
    // in api/service/custom_build_spec.go. The UI therefore
    // does NOT re-implement IPv4/IPv6/host/URL/key parsing, so it cannot
    // false-pass or false-reject against the server. Only presence/required
    // (per platform) is decided locally.
    //
    // Server error code -> localized message. `required` reuses the existing
    // per-field required keys; format codes reuse the existing per-field format
    // keys where one exists and fall back to a generic invalid-format key.
    const serverFormatMessageKeys: Record<string, string> = {
      key: 'CustomClientKeyInvalidFormat',
      server_ip: 'CustomClientHostInvalidFormat',
      api_server: 'CustomClientApiServerInvalidFormat',
      relay_server: 'CustomClientRelayServerInvalidFormat',
      version: 'CustomClientFieldInvalidFormat',
      app_name: 'CustomClientFieldInvalidFormat',
      website_url: 'CustomClientWebsiteUrlInvalidFormat',
      privacy_policy_url: 'CustomClientPrivacyPolicyInvalidFormat',
      download_url: 'CustomClientDownloadUrlInvalidFormat',
      company_name: 'CustomClientCompanyNameInvalidFormat',
      app_icon_url: 'CustomClientAppIconUrlInvalidFormat',
      app_logo_url: 'CustomClientAppLogoUrlInvalidFormat',
      privacy_screen_url: 'CustomClientPrivacyScreenUrlInvalidFormat',
    }
    // `incompatible` marks a value that is valid on its own but cannot combine
    // with the current requirements (hide_cm — see ValidateHiddenConnectionManagement).
    // Unlike format codes, the remedy is another field's value, so the message
    // explains the combination rather than the value's format.
    const serverIncompatibleMessageKeys: Record<string, string> = {
      pass_approve_mode: 'CustomClientPassApproveModeIncompatible',
    }
    const serverFieldMessage = (field: string, code?: string) => {
      if (code === 'required') return requiredMessage(field)
      if (code === 'incompatible') return T(serverIncompatibleMessageKeys[field] || 'CustomClientFieldIncompatible')
      return T(serverFormatMessageKeys[field] || 'CustomClientFieldInvalidFormat')
    }
    const serverFieldError = (field: string) => serverFieldErrors.value[field] || ''
    // Optional fields the form can display server errors for. They are never
    // locally required (requiredFieldNames), so their errors arrive only from
    // the create response: URL format codes (website_url/privacy_policy_url/
    // download_url), the company_name length cap, the branding image URL format
    // codes (app_icon_url/app_logo_url/privacy_screen_url), and the hide_cm/
    // pass_approve_mode compatibility code.
    const serverErrorFieldNames = [
      ...requiredFieldNames, 'website_url', 'privacy_policy_url', 'download_url', 'company_name', 'pass_approve_mode',
      // Image branding fields: no local format rules, but upload rejections and
      // server create-response reasons (including an unresolvable asset URL) for
      // them are displayed inline.
      'app_icon_url', 'app_logo_url', 'privacy_screen_url',
    ]

    // --- Image-field upload guard ---
    // The upload endpoint (/admin/file/upload) accepts PNG only, up to 5 MB by
    // actual bytes (api/http/controller/admin/file.go). Guard the selection
    // client-side so the obvious rejections never leave the browser, and map a
    // server-side rejection (a concurrent editor can consume the whole cap) to
    // the same per-field inline error instead of only a global toast.
    const IMAGE_UPLOAD_FIELDS = ['app_icon_url', 'app_logo_url', 'privacy_screen_url']
    const IMAGE_UPLOAD_MAX_BYTES = 5 * 1024 * 1024
    const applyUploadFieldError = (field: string, message: string) => {
      if (!IMAGE_UPLOAD_FIELDS.includes(field)) return
      serverFieldErrors.value = { ...serverFieldErrors.value, [field]: message }
      invalidFields.value = { ...invalidFields.value, [field]: [message] }
      syncFieldAria()
    }
    // Classifies a rejected upload envelope/HTTP error into a localized inline
    // message. The two known server rejections use fixed English strings
    // ("file too large (max 5 MB)", "only PNG files allowed"); matching them
    // keeps the field error consistent with the client-side guard messages.
    const uploadRejectionMessage = (e: ApiFailure | null | undefined) => {
      const raw = Number.isInteger(e?.code) ? e?.message : e?.response?.data?.message
      const text = typeof raw === 'string' ? raw : ''
      if (/file too large/i.test(text)) return T('ImageFieldSizeError')
      if (/only PNG/i.test(text)) return T('ImageFieldPngOnlyError')
      return T('ImageFieldUploadFailedError')
    }
    // Decodes a selected File cheaply to check icon geometry. Resolves null
    // when the bytes are not a decodable image. Never called for pasted URLs.
    const readImageDimensions = (file: File) => new Promise<{ width: number; height: number } | null>((resolve) => {
      const url = URL.createObjectURL(file)
      const image = new Image()
      image.onload = () => {
        URL.revokeObjectURL(url)
        resolve({ width: image.naturalWidth, height: image.naturalHeight })
      }
      image.onerror = () => {
        URL.revokeObjectURL(url)
        resolve(null)
      }
      image.src = url
    })
    const uploadImage = async (opts: { file?: File } | null | undefined, field: string) => {
      if (!IMAGE_UPLOAD_FIELDS.includes(field)) return
      const file = opts?.file
      if (!file) return
      clearFieldError(field)
      if (file.type !== 'image/png' && !file.name.toLowerCase().endsWith('.png')) {
        applyUploadFieldError(field, T('ImageFieldPngOnlyError'))
        return
      }
      if (file.size > IMAGE_UPLOAD_MAX_BYTES) {
        applyUploadFieldError(field, T('ImageFieldSizeError'))
        return
      }
      if (field === 'app_icon_url') {
        const dimensions = await readImageDimensions(file)
        if (!dimensions) {
          applyUploadFieldError(field, T('ImageFieldNotImageError'))
          return
        }
        if (dimensions.width !== dimensions.height || dimensions.width < 16) {
          applyUploadFieldError(field, T('ImageFieldSquareError'))
          return
        }
      }
      try {
        const fd = new FormData()
        fd.append('file', file)
        const res = await uploadFile(fd)
        const data = res?.data as { url?: string } | undefined
        if (data?.url) {
          form[field] = data.url
          ElMessage.success(T('OperationSuccess'))
        } else {
          applyUploadFieldError(field, T('ImageFieldUploadFailedError'))
        }
      } catch (e) {
        // The request is configured with skipErrorMessage, so the admin client
        // does not toast here: the field inline error below is the only
        // failure surface. Unexpected non-request failures are still logged.
        // Rejections are untyped: an Error with envelope fields merged on, a
        // raw failed-envelope body, or something unexpected.
        const failure = e as ApiFailure | undefined
        const isInterceptorHandledFailure = isAdminApiError(e)
          || Boolean(failure?.response || failure?.request)
          || (failure?.code !== undefined && Number.isInteger(failure.code) && failure.code !== 0)
        if (isInterceptorHandledFailure) {
          applyUploadFieldError(field, uploadRejectionMessage(failure))
        } else {
          applyUploadFieldError(field, T('ImageFieldUploadFailedError'))
          // Bounded diagnostic only: an unexpected failure can still carry the
          // upload request config, so the raw object must never be printed.
          console.error('Custom client image upload failed:', failure?.message || String(e))
        }
      }
    }

    // The requirement inputs (platform, hide_cm — see requiredFieldSet) decide
    // which fields the server requires, so a change to either invalidates any
    // snapshot captured before it. Shared by applyServerFieldErrors (per-field
    // staleness) and isSubmittedSnapshotCurrent (whole-form staleness). Callers
    // pass a captured snapshot; the caller decides what a missing snapshot means.
    const submittedRequirementInputsMatch = (snapshot: SubmittedSnapshot) =>
      snapshot.platform === form.platform && snapshot.hide_cm === form.hide_cm

    // Apply the per-field reasons from a create response. Fields the form can
    // display (serverErrorFieldNames) are highlighted; unknown fields are ignored.
    // The server message is the display source (`:error`), while invalidFields
    // keeps ARIA and focus behavior aligned with the existing schema.
    //
    // A create response describes the exact form state that was submitted. If the
    // user edits a field while the request is in flight, the response is stale for
    // that field. Pass the snapshot captured at submit time so an old error is
    // never mapped onto a newer value: a change to an input that decides which
    // fields the server requires (platform, hide_cm — see requiredFieldSet)
    // invalidates the whole classification, otherwise only the errors whose field
    // value changed are dropped. Without a snapshot the caller is assumed to be
    // applying a response for the current state (legacy/tests).
    const applyServerFieldErrors = async (fields: FieldReason[] | null | undefined, snapshot?: SubmittedSnapshot | null) => {
      const applicable = (fields || []).filter((entry) => serverErrorFieldNames.includes(entry.field))
      if (!applicable.length) return false
      if (snapshot && !submittedRequirementInputsMatch(snapshot)) return false
      const current = snapshot
        ? applicable.filter((entry) => snapshot.values[entry.field] === form[entry.field])
        : applicable
      if (!current.length) return false
      const nextMessages = { ...serverFieldErrors.value }
      const nextInvalidFields = { ...invalidFields.value }
      for (const { field, code } of current) {
        const message = serverFieldMessage(field, code)
        nextMessages[field] = message
        nextInvalidFields[field] = [message]
      }
      serverFieldErrors.value = nextMessages
      invalidFields.value = nextInvalidFields
      // `:error` drives the el-form-item error state; do not call validateField
      // here because a passing local rule would flip the field back to success
      // and hide the server message.
      await nextTick()
      await focusFirstInvalid(nextInvalidFields)
      syncFieldAria()
      return true
    }

    // Every form field the create request actually sends. custom_json carries all
    // of PRESET_FIELDS, while platform/version/app_name travel as record columns
    // (`name` simply duplicates app_name). requiredFieldNames is a subset of this
    // union, so the per-field error matching below still finds every displayable
    // field. PRESET_FIELDS is declared further down as the single source of truth
    // for custom_json, so read it lazily (at submit time) to avoid a TDZ reference
    // during setup. All of these fields hold primitives (strings/booleans), so
    // strict equality is an exact comparison.
    const SUBMITTED_RECORD_FIELDS = ['platform', 'version', 'app_name']
    const submittedFieldNames = () =>
      Array.from(new Set([...PRESET_FIELDS, ...SUBMITTED_RECORD_FIELDS]))

    // Capture the values of every submitted field so a late server response can be
    // matched against the state it actually describes. platform and hide_cm are
    // the requirement inputs (see requiredFieldSet); if either changes while the
    // request is in flight, the whole classification is stale. The loaded preset
    // selection is part of the submitted state too: the create carries its
    // preset_id provenance, so switching presets in flight is an in-flight edit.
    const snapshotSubmittedFields = (): SubmittedSnapshot => {
      const values: Record<string, unknown> = {}
      for (const field of submittedFieldNames()) values[field] = form[field]
      return {
        platform: values.platform,
        hide_cm: form.hide_cm,
        presetId: selectedPresetId.value || null,
        values,
      }
    }

    // True when the live form still matches the exact state that was submitted.
    // Reuses the error-path semantics: the requirement inputs must match, the
    // preset selection must be unchanged, and every submitted field must be
    // unchanged. A preset switch is an in-flight edit even when the new preset's
    // config is identical, so the newer selection must never be cleared by
    // resetForm. The create serializes the whole payload, so an in-flight edit
    // to ANY sent field — required or not (company_name, enable_audio,
    // app_icon_url, ...) — makes the response/clear stale. Clearing the form is
    // only safe while this holds; otherwise the user edited something in flight
    // and we keep it (the build was still created).
    const isSubmittedSnapshotCurrent = (snapshot: SubmittedSnapshot | null | undefined) => {
      if (!snapshot || !submittedRequirementInputsMatch(snapshot)) return false
      if ((snapshot.presetId || null) !== (selectedPresetId.value || null)) return false
      return Object.keys(snapshot.values).every((field) => snapshot.values[field] === form[field])
    }

    // Classify a build-create or preset-save failure. A 400 carries
    // machine-readable per-field reasons (data.fields) and the admin client
    // has already toasted a bounded server message;
    // `applyServerFieldErrors` applies those reasons or, per F-B, intentionally
    // drops a stale response. Both outcomes are expected and already surfaced,
    // so they are reported without an error object. Logging the raw request
    // error would expose the submitted custom_json (including
    // permanent_password) and the api-token in the console. Only a genuinely
    // unexpected failure is logged, in a bounded form that never includes the
    // request internals.
    const reportCreateBuildFailure = async (error: unknown, snapshot?: SubmittedSnapshot | null) => {
      // A failed envelope arrives as the raw body object, so it carries no
      // admin-client marker and not necessarily data.fields.
      // A numeric nonzero code is the handled-envelope signal, the
      // same predicate the upload flow uses (isInterceptorHandledFailure).
      const e = error as ApiFailure | undefined
      const envelopeFailure = e?.code !== undefined && Number.isInteger(e.code) && e.code !== 0
      const fields = e?.response?.data?.data?.fields
        || (envelopeFailure ? e?.data?.fields : null)
      if (fields || envelopeFailure || isAdminApiError(error) || Boolean(e?.response || e?.request) || e?.interceptorHandled) {
        await applyServerFieldErrors(fields, snapshot)
        return
      }
      console.error('Custom client build request failed:', e?.message || String(error))
    }

    // Presence predicate only: drives when a field needs its required rule.
    // It carries no format semantics.
    const rules = computed(() => Object.fromEntries(
      requiredFieldNames
        .map((field) => {
          const fieldRules = []
          if (isRequiredField(field)) fieldRules.push(requiredRule(field))
          return [field, fieldRules]
        })
        .filter(([, fieldRules]) => fieldRules.length > 0)
    ))

    const useServerKey = async () => {
      if (!serverConfigDefaults.key) return
      form.key = serverConfigDefaults.key
      clearFieldError('key')
      // The key format is server-owned; only refresh presence/required state.
      syncFieldAria()
    }

    // --- Local-IP picker (issue #82) ---
    // Candidates come from the admin-only GET /admin/config/server_addresses:
    // the server's own interface addresses, enumerated server-side
    // (api/service/network_addresses.go). Each row is labeled with its source
    // interface so a Docker bridge/container address is recognizable. Prefill
    // only — every field stays freely editable after selection.
    const localAddressPicker = reactive({
      visible: false,
      field: '',
      loading: false,
      error: '',
      addresses: [] as LocalAddressCandidate[],
    })
    const LOCAL_ADDRESS_FIELDS = ['server_ip', 'api_server', 'relay_server']
    // api_server requires a full URL while interface candidates are bare
    // addresses. Replace only the host of an existing valid HTTP(S) URL so its
    // scheme, port, path, and other endpoint components remain intact; an empty
    // field defaults to https://. Host/Relay retain an existing explicit numeric
    // port and bracket IPv6 only when adding that port; without a port, candidates
    // stay bare. Nothing is locked afterwards.
    const localAddressPrefillValue = (field: string, candidate?: LocalAddressCandidate) => {
      const address = candidate?.address || ''
      if (!address) return address
      // Local-address fields are text inputs, so their values are strings.
      const current = form[field] as string
      if (field !== 'api_server') {
        // Host/Relay accept bare IP/hostname values or host:port endpoints;
        // an unbracketed IPv6 literal has multiple colons and is not mistaken
        // for an endpoint port. Keep the existing port text unchanged.
        const explicitPort = current.match(/^\[[^\]]+\]:([0-9]+)$/)?.[1]
          || current.match(/^[^:]+:([0-9]+)$/)?.[1]
        const portNumber = Number(explicitPort)
        if (!Number.isInteger(portNumber) || portNumber === 0 || portNumber > 65535) return address
        const host = address.includes(':') && !address.startsWith('[') ? `[${address}]` : address
        return `${host}:${explicitPort}`
      }
      const host = address.includes(':') && !address.startsWith('[') ? `[${address}]` : address
      // Do not use the browser URL parser here: Go's url.ParseRequestURI accepts
      // endpoint forms such as scoped IPv6 and an explicit empty port that the
      // browser normalizes or rejects. This is component surgery, not validation;
      // retain the raw port suffix and path/query/fragment exactly as entered.
      const parts = current.match(/^(https?:\/\/)([^/?#]*)([\s\S]*)$/i)
      if (parts && !parts[2].includes('@')) {
        // For server-valid URLs, a trailing colon and optional digits form
        // the port suffix (including an explicit empty port). Colons inside
        // bracketed IPv6 cannot match because the closing bracket follows them.
        // Keep the raw suffix rather than normalizing other components.
        const port = parts[2].match(/:[0-9]*$/)?.[0] || ''
        return parts[1] + host + port + parts[3]
      }
      return (/^http:\/\//i.test(current) ? 'http://' : 'https://') + host
    }
    const openLocalAddressPicker = async (field: string) => {
      if (!LOCAL_ADDRESS_FIELDS.includes(field)) return
      // House lifecycleGuard pattern with one key per request stream: reopening
      // bumps the generation, so a response from the previous open can never
      // overwrite the newer one and only the newest request clears `loading`;
      // the shared `mounted` flag covers unmount.
      const generation = lifecycleGuard.start('localAddresses')
      localAddressPicker.field = field
      localAddressPicker.visible = true
      localAddressPicker.loading = true
      localAddressPicker.error = ''
      localAddressPicker.addresses = []
      try {
        const res = await fetchServerAddresses()
        if (!lifecycleGuard.isCurrent('localAddresses', generation)) return
        localAddressPicker.addresses = (res?.data as { addresses?: LocalAddressCandidate[] } | undefined)?.addresses || []
        localAddressPicker.loading = false
      } catch (e) {
        if (!lifecycleGuard.isCurrent('localAddresses', generation)) return
        localAddressPicker.error = T('CustomClientLocalIpLoadError')
        localAddressPicker.loading = false
      }
    }
    const useLocalAddress = (candidate: LocalAddressCandidate) => {
      const field = localAddressPicker.field
      if (!LOCAL_ADDRESS_FIELDS.includes(field) || !candidate?.address) return
      form[field] = localAddressPrefillValue(field, candidate)
      clearFieldError(field)
      syncFieldAria()
      localAddressPicker.visible = false
    }
    // Wired to the dialog's @close: closing also invalidates whatever fetch is
    // still in flight for that dialog so a late response is ignored.
    const closeLocalAddressPicker = () => {
      lifecycleGuard.start('localAddresses')
      localAddressPicker.visible = false
    }

    const isFieldInvalid = (field: string) => Boolean(invalidFields.value[field])
    const fieldInputId = (field: string) => `custom-client-${field}-input`
    const syncFieldAria = async () => {
      if (typeof document === 'undefined') return
      await nextTick()
      for (const field of serverErrorFieldNames) {
        const control = document.getElementById(fieldInputId(field))
        if (!control) continue
        const invalid = isFieldInvalid(field)
        control.setAttribute('aria-required', String(isRequiredField(field)))
        control.setAttribute('aria-invalid', String(invalid))
        if (invalid) control.setAttribute('aria-describedby', fieldErrorId(field))
        else control.removeAttribute('aria-describedby')
      }
    }
    // requiredFieldSet and invalidFields participate so ARIA follows the
    // per-platform required policy and both local and server-provided field
    // errors.
    watch([requiredFieldSet, invalidFields], syncFieldAria, { deep: true, flush: 'post' })
    const clearFieldError = (field: string) => {
      if (invalidFields.value[field]) {
        const nextInvalidFields = { ...invalidFields.value }
        delete nextInvalidFields[field]
        invalidFields.value = nextInvalidFields
      }
      if (serverFieldErrors.value[field]) {
        const nextServerFieldErrors = { ...serverFieldErrors.value }
        delete nextServerFieldErrors[field]
        serverFieldErrors.value = nextServerFieldErrors
      }
      formRef.value?.clearValidate?.(field)
      syncFieldAria()
    }
    // The hide_cm compatibility rule is server-owned
    // (ValidateHiddenConnectionManagement: pass_approve_mode must be
    // "password"). Surfacing explains the combination through the same
    // field-error pipeline a create response uses (`incompatible` code path in
    // serverFieldMessage); approve mode is never switched automatically.
    const hideCmApproveModeConflict = () =>
      form.hide_cm && form.pass_approve_mode !== 'password'
    const surfacePassApproveModeIncompatibility = async () => {
      const message = serverFieldMessage('pass_approve_mode', 'incompatible')
      serverFieldErrors.value = { ...serverFieldErrors.value, pass_approve_mode: message }
      invalidFields.value = { ...invalidFields.value, pass_approve_mode: [message] }
      await focusFirstInvalid({ pass_approve_mode: [message] })
    }
    const onHideConnectionManagementChange = () => {
      clearFieldError('permanent_password')
      clearFieldError('pass_approve_mode')
      if (hideCmApproveModeConflict()) surfacePassApproveModeIncompatibility()
    }
    const onApproveModeChange = () => {
      clearFieldError('pass_approve_mode')
      if (hideCmApproveModeConflict()) surfacePassApproveModeIncompatibility()
    }
    const onPlatformChange = () => {
      invalidFields.value = {}
      serverFieldErrors.value = {}
      formRef.value?.clearValidate?.()
      syncFieldAria()
    }
    // Reveal the tab that owns the field before focusing: every pane stays
    // rendered (:lazy="false"), but a control in a hidden pane cannot take
    // focus. Covers server data.fields, upload errors and the hide_cm /
    // approve-mode incompatibility, which all route through this helper.
    const focusFirstInvalid = async (fields?: Record<string, unknown> | null) => {
      // Follow the canonical visual order (tab order, then position within the
      // tab) instead of the server field list's arbitrary order, so the first
      // focused error is the first one the user would see.
      const firstInvalidField = Object.keys(FIELD_TAB)
        .find((field) => serverErrorFieldNames.includes(field) && fields?.[field])
      if (!firstInvalidField) return
      const owningTab = FIELD_TAB[firstInvalidField]
      if (owningTab) activeTab.value = owningTab
      await nextTick()
      const field = formRef.value?.fields?.find((entry) => entry.prop === firstInvalidField)
      const control = document.getElementById(fieldInputId(firstInvalidField))
        || field?.$el?.querySelector('input, textarea, [role="combobox"], button')
      control?.focus?.({ preventScroll: true })
      formRef.value?.scrollToField?.(firstInvalidField)
    }
    const validateBuildForm = async () => {
      if (!formRef.value) return false
      // hide_cm requires pass_approve_mode === 'password' (server-owned
      // compatibility rule, ValidateHiddenConnectionManagement). No local rule
      // covers that pair, so formRef.validate would pass and the create would be
      // rejected by the server after a needless request, with the inline
      // incompatibility hidden for the duration of the round trip. Re-check the
      // same helper the change handlers use, keep the existing inline error
      // visible through the shared field-error pipeline, and block submit.
      if (hideCmApproveModeConflict()) {
        await surfacePassApproveModeIncompatibility()
        return false
      }
      // An active image-upload error (client-side guard or a rejected upload
      // response, applied by applyUploadFieldError) is invisible to
      // formRef.validate: image fields are optional with no rules and the
      // create response carries no per-field codes for them, so the plain wipe
      // below would drop the inline error and submit with branding silently
      // dropped. Snapshot the upload-field messages and, while one is active,
      // block submit and keep it displayed either way; both display paths are
      // self-clearing (input @input / uploadImage on a new attempt), so an
      // error reaching submit is current for the value being sent.
      const activeUploadMessages = Object.fromEntries(
        IMAGE_UPLOAD_FIELDS
          .filter((field) => serverFieldErrors.value[field])
          .map((field) => [field, serverFieldErrors.value[field]]),
      )
      invalidFields.value = {}
      serverFieldErrors.value = {}
      const valid = await formRef.value.validate().catch(async (fields) => {
        invalidFields.value = fields || {}
        await focusFirstInvalid(fields)
        return false
      })
      // serverFieldErrors stores the display message, invalidFields the
      // message array — same shapes the wipe just reset them to.
      if (Object.keys(activeUploadMessages).length) {
        serverFieldErrors.value = { ...serverFieldErrors.value, ...activeUploadMessages }
        invalidFields.value = {
          ...invalidFields.value,
          ...Object.fromEntries(Object.entries(activeUploadMessages).map(([field, message]) => [field, [message]])),
        }
        // Schema validation already focused its own first invalid field on
        // failure; focus the upload error only when the schema itself passed.
        if (valid !== false) await focusFirstInvalid(activeUploadMessages)
        syncFieldAria()
        return false
      }
      return valid !== false
    }
    const canPreservePresetPassword = (presetName: string) =>
      !presetPasswordClearIntent.value
      && !String(form.permanent_password ?? '').trim()
      && presets.value.find((preset) => preset.name === presetName)?.has_permanent_password === true

    const validatePresetPassword = async (presetName: string) => {
      if (!form.hide_cm || String(form.permanent_password ?? '').trim() || canPreservePresetPassword(presetName)) return true
      invalidFields.value = {
        ...invalidFields.value,
        permanent_password: [requiredMessage('permanent_password')],
      }
      try {
        await formRef.value?.validateField?.('permanent_password')
      } catch (_) {
        // The form item renders the existing concise rule message.
      }
      await focusFirstInvalid({ permanent_password: [requiredMessage('permanent_password')] })
      return false
    }

    const resetFormFields = () => {
      Object.assign(form, FORM_DEFAULTS)
      explicitPresetFields.value = new Set()
      presetPasswordClearIntent.value = false
      showPermanentPassword.value = false
      invalidFields.value = {}
      serverFieldErrors.value = {}
      formRef.value?.clearValidate?.()
    }

    // Tab labels append the number of fields the current errors point at so a
    // tab that is not open still shows it holds something to fix. Errors are
    // cleared per field as they are fixed, so the count follows automatically.
    const invalidTabCount = (name: string) =>
      Object.keys(invalidFields.value).filter((field) => FIELD_TAB[field] === name).length
    const tabLabel = (name: string) => {
      const base = T(BUILDER_TABS.find((tab) => tab.name === name)?.labelKey || name)
      const count = invalidTabCount(name)
      return count ? `${base} (${count})` : base
    }

    const builds = ref<BuildRow[]>([])
    const buildHistoryStatus = ref('')
    const buildHistoryError = ref(false)
    const presetsError = ref(false)
    const loading = ref(false)
    const submitting = ref(false)
    const downloadingBuildId = ref<number | null>(null)
    // versionsState: 'loading' | 'ready' | 'empty' | 'error'.
    // Нужно различать
    // "ещё грузится" и "загрузилось, но пусто/ошибка", чтобы:
    //   - loadPresetIntoForm не подменял сохранённую версию значением каталога
    //     при 'empty'/'error' (иначе форма скрывает проблему);
    //   - submitBuild и StartBuild были заблокированы для ВСЕХ не-ready состояний.
    const versionsState = ref<'loading' | 'ready' | 'empty' | 'error'>('loading')
    const versionsReady = computed(() => versionsState.value === 'ready')
    // Android remains a valid persisted enum value for legacy presets, but the
    // backend production capability gate keeps it unavailable until validated.
    const productionPlatformReady = computed(() => form.platform === 'windows' || form.platform === 'linux')
    const page = ref(1)
    const pageSize = ref(10)
    const buildSortOrder = ref('desc')
    const total = ref(0)
    const versions = ref<VersionRow[]>([])
    const versionsError = ref('')
    // One component guard for all async state operations. Per-operation generations
    // let the initial requests run in parallel while invalidating older refreshes.
    const requestGenerations: Record<string, number> = Object.create(null)
    const lifecycleGuard = {
      mounted: false,
      start (key: string): number {
        requestGenerations[key] = (requestGenerations[key] || 0) + 1
        return requestGenerations[key]
      },
      isCurrent (key: string, generation: number): boolean {
        return lifecycleGuard.mounted && requestGenerations[key] === generation
      },
    }

    let silentBuildsPending = false

    // при silent=true не дёргаем спиннер — для фонового поллинга.
    const loadBuilds = async (silent = false) => {
      if (!lifecycleGuard.mounted || (silent && (loading.value || silentBuildsPending))) return null
      if (silent) silentBuildsPending = true
      const generation = lifecycleGuard.start('builds')
      if (!silent) {
        loading.value = true
        buildHistoryError.value = false
      }
      try {
        const res = await list({ page: page.value, page_size: pageSize.value, sort_by: 'created_at', sort_order: buildSortOrder.value })
        if (!lifecycleGuard.isCurrent('builds', generation)) return generation
        const nextBuilds = res.data!.list || []
        if (silent) announceBuildStatusChanges(builds.value, nextBuilds)
        buildHistoryError.value = false
        builds.value = nextBuilds
        total.value = res.data!.total || 0
      } catch (e) {
        // The admin client already toasted the bounded server message, so only
        // a bounded diagnostic is logged here. Logging the raw request error
        // would print the api-token and the request body.
        if (lifecycleGuard.isCurrent('builds', generation)) {
          buildHistoryError.value = true
          const message = (e as ApiFailure | undefined)?.message
          console.error('Failed to load custom builds:', message || String(e))
        }
      } finally {
        if (silent) silentBuildsPending = false
        if (lifecycleGuard.isCurrent('builds', generation) && !silent) loading.value = false
      }
      if (lifecycleGuard.isCurrent('builds', generation)) ensurePolling()
      return generation
    }

    // история билдов не обновлялась сама — строки висели в pending/building,
    // пока пользователь не перезагрузит. Поллим список пока есть незавершённые
    // билды и останавливаемся, когда все терминальные.
    const POLL_MS = 12000
    let pollTimer: ReturnType<typeof setInterval> | null = null
    const hasActiveBuilds = () =>
      builds.value.some((b) => b.status !== undefined && ['pending', 'building', 'downloading', 'extracting'].includes(b.status))
    const announceBuildStatusChanges = (previousBuilds: BuildRow[], nextBuilds: BuildRow[]) => {
      const previousById = new Map(previousBuilds.map((build) => [build.id, build.status]))
      const changedBuilds = nextBuilds.filter((build) =>
        previousById.has(build.id) && previousById.get(build.id) !== build.status
      )
      if (!changedBuilds.length) return
      buildHistoryStatus.value = T('BuildHistoryStatusChanged', {
        param: changedBuilds
          .map((build) => `${build.app_name || `#${build.id}`} — ${T(statusLabel(build.status))}`)
          .join('; '),
      })
    }
    const stopPolling = () => {
      if (pollTimer) {
        clearInterval(pollTimer)
        pollTimer = null
      }
    }
    const ensurePolling = () => {
      if (!lifecycleGuard.mounted) return
      if (!hasActiveBuilds()) {
        stopPolling()
        return
      }
      if (pollTimer) return
      pollTimer = setInterval(async () => {
        if (!lifecycleGuard.mounted) {
          stopPolling()
          return
        }
        const generation = await loadBuilds(true)
        if (generation !== null && lifecycleGuard.isCurrent('builds', generation) && !hasActiveBuilds()) stopPolling()
      }, POLL_MS)
    }
    let actionBarResizeObserver: ResizeObserver | null = null
    onUnmounted(() => {
      lifecycleGuard.mounted = false
      stopPolling()
      actionBarResizeObserver?.disconnect()
    })

    const presets = ref<PresetRow[]>([])
    const selectedPresetId = ref<number | null>(null)
    const presetChoice = ref<number | null>(null)
    const switchingPreset = ref(false)
    const presetSelectRef = ref<{ focus?: () => void } | null>(null)
    const selectedPreset = computed(() => presets.value.find((preset) => preset.id === selectedPresetId.value) || null)
    const clearSavedPresetPassword = () => {
      if (selectedPreset.value?.has_permanent_password !== true) return
      form.permanent_password = ''
      presetPasswordClearIntent.value = true
      showPermanentPassword.value = false
      clearFieldError('permanent_password')
    }
    const loadPresets = async () => {
      if (!lifecycleGuard.mounted) return
      const generation = lifecycleGuard.start('presets')
      try {
        const res = await listPresets({ page: 1, page_size: 100 })
        if (!lifecycleGuard.isCurrent('presets', generation)) return
        presetsError.value = false
        presets.value = res.data!.list || []
      } catch (e) {
        // Bounded diagnostic: a raw request error can carry the api-token.
        if (lifecycleGuard.isCurrent('presets', generation)) {
          presetsError.value = true
          const message = (e as ApiFailure | undefined)?.message
          console.error('Failed to load custom presets:', message || String(e))
        }
      }
    }

    // Single source of truth for the fields persisted inside custom_json.
    // Used by loadPresetIntoForm + saveCurrentAsPreset + submitBuild — extending one
    // without the other reintroduces the "saved but not restored" bug.
    // platform/version/app_name are stored on the preset record itself, not in custom_json.
    const PRESET_FIELDS = ['server_ip','key','api_server','relay_server','company_name','download_url','website_url','privacy_policy_url','direction','pass_approve_mode','permanent_password','deny_lan','enable_direct_ip','auto_close','hide_cm','theme','remove_wallpaper','remove_new_version_notif','permissions_type','enable_keyboard','enable_clipboard','enable_file_transfer','enable_audio','enable_tcp','enable_remote_restart','enable_recording','enable_blocking_input','enable_remote_modi','enable_printer','enable_camera','enable_terminal','cycle_monitor','x_offline','android_app_id','app_icon_url','app_logo_url','privacy_screen_url','hide_powered_by','hide_help_cards','hide_username_on_card','main_window_always_on_top','hide_account_password_login','hide_general_settings','hide_security_settings','hide_network_settings','hide_server_settings','hide_proxy_settings','hide_remote_printer_settings','hide_websocket_settings','hide_stop_service','one_way_clipboard_redirection','one_way_file_transfer','allow_logon_screen_password','disable_change_id','disable_change_permanent_password']

    const captureDraft = () => builderDraftSnapshot(form, submittedFieldNames(), selectedPresetId.value, presetPasswordClearIntent.value)
    const draftBaseline = ref(captureDraft())
    const markDraftClean = () => { draftBaseline.value = captureDraft() }
    const dirty = computed(() => !builderDraftEqual(draftBaseline.value, captureDraft()))
    const confirmDraftReplacement = () => !dirty.value ? Promise.resolve(true) :
      ElMessageBox.confirm(T('UnsavedChanges'), {
        confirmButtonText: T('DiscardChanges'), cancelButtonText: T('Cancel'), type: 'warning',
      }).then(() => true, () => false)

    const applyServerConfigDefaults = (updateBaseline = true) => {
      for (const field of Object.keys(serverConfigDefaults)) {
        if (explicitPresetFields.value.has(field) || form[field]) continue
        // Late defaults are not user edits and must not overwrite an
        // intentionally cleared value from a loaded/saved draft.
        if (updateBaseline && form[field] !== draftBaseline.value.values[field]) continue
        form[field] = serverConfigDefaults[field]
        if (updateBaseline) draftBaseline.value.values[field] = form[field]
      }
    }

    // Whether the deployment config carries public_api_server (resolved by
    // loadConfig). Starts false (configuration unknown — no banner) and only
    // turns true on a successful config response without a public API address,
    // which drives the single informational banner in the branding-images
    // section: without a resolvable public origin, uploaded /upload/... values
    // cannot become public build links.
    const publicApiServerMissing = ref(false)

    const loadPresetIntoForm = (preset: PresetRow, prepared: ReturnType<typeof preparePresetDraft>) => {
      // The entire candidate was parsed before touching live fields or
      // provenance. Only known persisted fields are copied.
      resetFormFields()
      Object.assign(form, prepared.values)
      explicitPresetFields.value = new Set(prepared.explicitFields)
      applyServerConfigDefaults(false)
      selectedPresetId.value = preset.id ?? null
      presetChoice.value = preset.id ?? null
      markDraftClean()
      syncFieldAria()
      ElMessage.success(T('OperationSuccess'))
    }

    const onPresetSelect = async (id: number | null) => {
      const restoreChoice = () => { presetChoice.value = selectedPresetId.value }
      if (switchingPreset.value || submitting.value || savingPreset.value) {
        restoreChoice()
        return
      }
      const nextId = id || null
      if (nextId === selectedPresetId.value) {
        restoreChoice()
        return
      }
      const preset = nextId ? presets.value.find(p => p.id === nextId) : null
      let prepared
      try {
        if (nextId) prepared = preparePresetDraft(preset, FORM_DEFAULTS, PRESET_FIELDS, SUBMITTED_RECORD_FIELDS)
      } catch (e) {
        // The parser message can contain credentials; retain only a fixed
        // class label, never the message, input, or raw exception.
        const errorName = (e as ApiFailure | undefined)?.name
        console.error('preset custom_json parse error:', errorName === 'SyntaxError' ? 'SyntaxError' : 'Error')
        ElMessage.error(T('BuilderPresetInvalid'))
        restoreChoice()
        return
      }
      switchingPreset.value = true
      try {
        if (!await confirmDraftReplacement() || !lifecycleGuard.mounted) return
        if (preset) {
          if (presets.value.find(p => p.id === nextId) !== preset) {
            ElMessage.error(T('BuilderPresetInvalid'))
            return
          }
          loadPresetIntoForm(preset, prepared!)
        } else {
          resetForm()
        }
      } finally {
        restoreChoice()
        switchingPreset.value = false
      }
    }

    const savingPreset = ref(false)
    const { allowLeave } = useUnsavedChanges(dirty, computed(() => submitting.value || savingPreset.value || switchingPreset.value))
    onBeforeRouteLeave(allowLeave)

    const saveCurrentAsPreset = async () => {
      if (savingPreset.value || submitting.value || switchingPreset.value) return
      savingPreset.value = true
      // A preset payload is exactly PRESET_FIELDS + the record columns, so a
      // rejected save carries the same data.fields contract as a build create.
      // Snapshot the submitted values before the request so a late response is
      // not applied to a form that was edited in flight.
      let submittedSnapshot: SubmittedSnapshot | undefined
      try {
        const name = await ElMessageBox.prompt(T('PresetName'), T('SaveAsPreset'), {
          inputPlaceholder: 'My Preset',
          inputValue: selectedPreset.value?.name || '',
        })
        if (!name || !name.value) return
        if (!await validatePresetPassword(name.value)) return
        // Derived from PRESET_FIELDS so submit + save preset stay in sync.
        const customPayload: Record<string, unknown> = {}
        for (const f of PRESET_FIELDS) customPayload[f] = form[f]
        const customJson = JSON.stringify(customPayload)
        submittedSnapshot = snapshotSubmittedFields()
        const submittedClearIntent = presetPasswordClearIntent.value
        await createPreset({
          name: name.value,
          platform: form.platform,
          version: form.version,
          app_name: form.app_name,
          custom_json: customJson,
          preserve_permanent_password: canPreservePresetPassword(name.value),
        })
        ElMessage.success(T('OperationSuccess'))
        if (isSubmittedSnapshotCurrent(submittedSnapshot) && presetPasswordClearIntent.value === submittedClearIntent) markDraftClean()
        await loadPresets()
      } catch (e) {
        // Prompt cancellation stays silent. Reuse the build-create failure
        // handling so data.fields (for example the hide_cm/pass_approve_mode
        // incompatibility) renders through the same inline/ARIA pipeline and
        // the raw request error — which can carry custom_json/permanent_password
        // and the api-token header — is never logged.
        if (e === 'cancel' || e === 'close') return
        await reportCreateBuildFailure(e, submittedSnapshot)
      } finally {
        savingPreset.value = false
      }
    }

    const deletePreset = async (preset: PresetRow) => {
      if (submitting.value || savingPreset.value || switchingPreset.value) return
      switchingPreset.value = true
      try {
        await ElMessageBox.confirm(T('Confirm?', { param: `${T('Delete')} — ${preset.name || ''} (#${preset.id})` }), { type: 'warning' })
        if (!lifecycleGuard.mounted) return
        await removePreset({ id: preset.id })
        if (!lifecycleGuard.mounted) return
        if (selectedPresetId.value === preset.id) {
          selectedPresetId.value = null
          presetChoice.value = null
        }
        ElMessage.success(T('OperationSuccess'))
        await loadPresets()
        await nextTick()
        presetSelectRef.value?.focus?.()
      } catch (e) {
        // Errors are toasted globally by the admin client; log a bounded
        // diagnostic only. A raw request error can carry the api-token and the
        // request body.
        const message = (e as ApiFailure | undefined)?.message
        if (e !== 'cancel' && e !== 'close') console.error('Failed to delete custom preset:', message || String(e))
      } finally {
        switchingPreset.value = false
      }
    }

    const submitBuild = async () => {
      if (submitting.value || savingPreset.value || switchingPreset.value) return
      submitting.value = true
      try {
      if (!await validateBuildForm()) return
      if (!productionPlatformReady.value) {
        ElMessage.warning(T('ProductionPlatformUnavailable'))
        return
      }
      if (versionsState.value !== 'ready') {
        // Различаем loading / empty / error, чтобы пользователь понимал, чего ждать.
        const key = versionsState.value === 'loading'
          ? 'VersionListLoading'
          : versionsState.value === 'empty'
            ? 'VersionListEmpty'
            : 'VersionListError'
        ElMessage.warning(T(key))
        return
      }
      // Snapshot the submitted displayable values so a response that arrives
      // after an intervening edit is not applied to the newer form state.
      const submittedSnapshot = snapshotSubmittedFields()
      try {
        // Derived from PRESET_FIELDS so submit + save preset stay in sync.
        const customPayload: Record<string, unknown> = {}
        for (const f of PRESET_FIELDS) customPayload[f] = form[f]
        const customJson = JSON.stringify(customPayload)
        const createPayload: { name: string; platform: string; version: string; app_name: string; custom_json: string; preset_id?: number } = {
          name: form.app_name,
          platform: form.platform,
          version: form.version,
          app_name: form.app_name,
          custom_json: customJson,
        }
        // Source-preset provenance: while a preset is loaded, send its id so the
        // server snapshots the preset name onto the build at create time. With
        // no preset selected the field is omitted and the build is a "—" row.
        if (selectedPresetId.value) createPayload.preset_id = selectedPresetId.value
        await create(createPayload)
        // The build was created regardless of later edits, so always refresh the
        // list and toast success. Clear the form only while it still matches what
        // was submitted; if the user edited a field while the request was in
        // flight (the same race as the error path), keep those edits instead of
        // silently discarding them. `validateBuildForm` already cleared the field
        // errors recorded by the previous attempt, and a create failure never
        // reaches this branch, so no stale highlight can remain either way.
        ElMessage.success(T('OperationSuccess'))
        if (isSubmittedSnapshotCurrent(submittedSnapshot)) resetForm()
        loadBuilds()
      } catch (e) {
        // The server returns machine-readable per-field validation reasons
        // (data.fields) derived from the authoritative Go validators. Highlight
        // those exact fields instead of one generic toast; the admin client
        // still toasts the bounded server message. reportCreateBuildFailure also
        // drops a stale response (F-B) and never logs the raw request/response
        // object, which would leak custom_json/permanent_password and api-token.
        await reportCreateBuildFailure(e, submittedSnapshot)
      }
      } finally {
        submitting.value = false
      }
    }

    const deleteBuild = async (row: BuildRow) => {
      try {
        await ElMessageBox.confirm(T('Confirm?', { param: `${T('Delete')} — #${row.id}` }), { type: 'warning' })
        await remove({ id: row.id })
        ElMessage.success(T('OperationSuccess'))
        loadBuilds()
      } catch (e) {
        // Backend/network errors are already toasted globally by the admin
        // client; log a bounded diagnostic only for unexpected JS errors. A raw
        // request error can carry the api-token and the request body.
        const message = (e as ApiFailure | undefined)?.message
        if (e !== 'cancel') console.error('Failed to delete custom build:', message || String(e))
      }
    }

    // Internal reset after a successful, unchanged build is not a discard.
    const resetForm = () => {
      selectedPresetId.value = null
      presetChoice.value = null
      resetFormFields()
      markDraftClean()
    }
    const requestResetForm = async () => {
      if (submitting.value || savingPreset.value || switchingPreset.value) return
      switchingPreset.value = true
      try {
        if (await confirmDraftReplacement() && lifecycleGuard.mounted) resetForm()
      } finally {
        switchingPreset.value = false
      }
    }

    const downloadBuild = async (row: BuildRow) => {
      if (downloadingBuildId.value !== null) return
      downloadingBuildId.value = row.id ?? null
      try {
        const res = await download(row.id!)
        const contentType = (res.headers.get('content-type') || '').split(';', 1)[0].trim().toLowerCase()
        if (!['application/zip', 'application/octet-stream'].includes(contentType)) {
          throw new Error('Download failed')
        }
        const disposition = res.headers.get('content-disposition') || ''
        const filename = disposition.match(/filename="?([^";]+)"?/i)?.[1] || `custom-build-${row.id}.zip`
        downBlob(res.data, filename)
      } catch (e) {
        const failure = e as ApiFailure | undefined
        const isInterceptorHandledFailure = isAdminApiError(e)
          || Boolean(failure?.interceptorHandled)
          || Boolean(failure?.response || failure?.request)
          || (failure?.code !== undefined && Number.isInteger(failure.code) && failure.code !== 0)
        if (!isInterceptorHandledFailure) ElMessage.error(T('BuilderDownloadFailed'))
      } finally {
        downloadingBuildId.value = null
      }
    }

    const statusType = (s: string): 'info' | 'warning' | 'success' | 'danger' => {
      switch (s) {
        case 'pending': return 'info'
        case 'building': return 'warning'
        case 'downloading': return 'warning'
        case 'extracting': return 'warning'
        case 'done': return 'success'
        case 'failed': return 'danger'
        default: return 'info'
      }
    }

    const statusLabel = (s?: string): string | undefined => {
      switch (s) {
        case 'pending': return 'Pending'
        case 'building': return 'Building'
        case 'downloading': return 'Downloading'
        case 'extracting': return 'Extracting'
        case 'done': return 'Done'
        case 'failed': return 'Failed'
        default: return s
      }
    }

    const loadVersions = async () => {
      if (!lifecycleGuard.mounted) return
      const generation = lifecycleGuard.start('versions')
      versionsState.value = 'loading'
      versionsError.value = ''
      try {
        const res = await getVersions()
        if (!lifecycleGuard.isCurrent('versions', generation)) return
        const data = (res?.data || {}) as { versions?: VersionRow[]; error?: unknown; message?: string }
        const list = data.versions || []
        versions.value = list
        if (data.error || data.message) {
          // Prefer the bounded server explanation when present; the localized
          // fallback stays for an error state without one.
          const serverMessage = typeof data.message === 'string' ? data.message.trim() : ''
          versionsError.value = serverMessage || extractApiError(data, 'VersionListError')
          versionsState.value = 'error'
        } else {
          versionsError.value = ''
          versionsState.value = list.length > 0 ? 'ready' : 'empty'
        }
      } catch (e) {
        if (!lifecycleGuard.isCurrent('versions', generation)) return
        versionsError.value = extractApiError(e as ApiFailure | undefined, 'VersionListError')
        versions.value = []
        versionsState.value = 'error'
      }
    }

    const loadConfig = async () => {
      if (!lifecycleGuard.mounted) return
      const generation = lifecycleGuard.start('config')
      try {
        const res = await fetchConfig()
        if (!lifecycleGuard.isCurrent('config', generation)) return
        if (res?.data) {
          // retain server defaults separately so a partial preset can reset
          // the form and reapply them without overwriting explicit preset fields.
          // Issue #82 precedence applies ONLY to these defaults: the
          // env-configured public_* external address wins when set, otherwise
          // fall back to the operational value (which may legitimately be an
          // internal/Docker address). key stays operational-only.
          // applyServerConfigDefaults semantics are unchanged.
          const cfg = res.data as {
            public_api_server?: string
            id_server?: string
            key?: string
            api_server?: string
            public_id_server?: string
            public_relay_server?: string
            relay_server?: string
          }
          publicApiServerMissing.value = !cfg.public_api_server
          Object.assign(serverConfigDefaults, {
            server_ip: cfg.public_id_server || cfg.id_server || '',
            key: cfg.key || '',
            api_server: cfg.public_api_server || cfg.api_server || '',
            relay_server: cfg.public_relay_server || cfg.relay_server || '',
          })
          applyServerConfigDefaults()
        }
      } catch (e) {
        // Bounded diagnostic: a raw request error can carry the api-token.
        if (lifecycleGuard.isCurrent('config', generation)) {
          const message = (e as ApiFailure | undefined)?.message
          console.warn('fetchConfig failed:', message || String(e))
        }
      }
    }

    onMounted(async () => {
      lifecycleGuard.mounted = true
      syncFieldAria()
      loadBuilds()
      loadPresets()
      versionsState.value = 'loading'
      // Run getVersions and fetchConfig in parallel — server defaults must apply
      // immediately even if GitHub API is slow/unreachable.
      const versionsPromise = loadVersions()
      await loadConfig()
      // Wait for version list to settle (may already be done).
      await versionsPromise
    })

    // The sticky action bar overlaps fields scrolled into view, so its measured
    // height feeds the field scroll margins. Runs after mount (refs exist) and
    // follows wrapping/label changes; the 72px default covers the first frame.
    onMounted(() => {
      const formEl = formRef.value?.$el
      const barEl = actionBarRef.value
      if (!formEl || !barEl) return
      const applyBarHeight = (height: number) => {
        if (height > 0) formEl.style.setProperty('--builder-action-bar-height', `${Math.ceil(height)}px`)
      }
      applyBarHeight(barEl.getBoundingClientRect().height || 72)
      if (typeof ResizeObserver === 'undefined') return
      actionBarResizeObserver = new ResizeObserver((entries) => {
        const entry = entries[0]
        applyBarHeight(entry?.borderBoxSize?.[0]?.blockSize ?? entry?.contentRect?.height)
      })
      actionBarResizeObserver.observe(barEl)
    })

    const changeBuildSort = ({ prop, order }: { prop?: string; order?: 'ascending' | 'descending' | null }) => {
      if (prop !== 'created_at' || (order !== 'ascending' && order !== 'descending')) return
      const next = order === 'ascending' ? 'asc' : 'desc'
      if (buildSortOrder.value === next) return
      buildSortOrder.value = next
      page.value = 1
    }
    watch([page, pageSize, buildSortOrder], ([nextPage, nextSize], [, previousSize]) => {
      if (nextSize !== previousSize && nextPage !== 1) {
        page.value = 1
        return
      }
      loadBuilds()
    })


    return {
      form, formRef, actionBarRef, activeTab, tabLabel, dirty, rules, builds, buildHistoryStatus, loading, submitting, downloadingBuildId, versionsState, versionsReady, productionPlatformReady,
      page, pageSize, total, versions, changeBuildSort,
      versionsError, loadVersions, loadBuilds, loadPresets, buildHistoryError, presetsError, savingPreset,
      publicApiServerMissing,
       submitBuild, deleteBuild, requestResetForm, downloadBuild,
       statusType, statusLabel, T,
        presets, presetChoice, switchingPreset, selectedPreset, presetSelectRef, onPresetSelect, saveCurrentAsPreset, deletePreset, uploadImage,
       showPermanentPassword,
       clearSavedPresetPassword,
       useServerKey,
       serverConfigDefaults,
       localAddressPicker, openLocalAddressPicker, useLocalAddress, closeLocalAddressPicker,
      requiredMessage, isRequiredField, fieldInputId, fieldErrorId, isFieldInvalid, serverFieldError, clearFieldError, onHideConnectionManagementChange, onApproveModeChange, onPlatformChange,
    }
  },
})
</script>

<style scoped lang="scss">
.custom-client {
  width: 100%;
}

// The sticky action bar must be able to leave the card's clipping context.
.custom-client :deep(.new-build),
.custom-client :deep(.new-build .el-card__body) {
  overflow: visible;
}

// Keep field items and every focusable inside the form clear of the sticky
// header and action bar when scrolled into view (focus, Tab, scrollToField).
// The bar height is measured live, so a wrapped bar at 400% zoom stays correct.
.custom-client :deep(.new-build :is(input, select, textarea, button, a[href], [tabindex], [role='combobox'], [role='switch'], [role='tab'])),
.custom-client :deep(.el-form-item),
.builder-setting-row {
  scroll-margin-top: calc(var(--app-header-height, 64px) + var(--builder-action-bar-height, 72px) + 16px);
}

.mb-20 {
  margin-bottom: 20px;
}

// Intrinsic responsive field grid; replaces the former el-row/el-col layout.
// min() keeps a single usable column on narrow viewports.
.builder-fields {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 320px), 1fr));
  gap: 0 20px;

  :deep(.el-input),
  :deep(.el-select) {
    max-width: 520px;
  }
}

// A field that owns a whole row: long inputs and the branding image editors.
.builder-field--full {
  grid-column: 1 / -1;
}

// Full-width rows are not re-capped by the generic 520px control limit, so the
// branding image fields can use their 760px row.
.builder-field--full :deep(.el-input),
.builder-field--full :deep(.el-select) {
  max-width: 100%;
}

// Branding image editors read as one-up rows with a bounded width.
.builder-field--image {
  max-width: 760px;
}

// Sticky build action bar: stays at the top of the New Build card while the
// form scrolls, and stops at the card boundary. The opaque surface keeps
// fields from showing through; its measured height feeds scroll-margin-top.
.builder-action-bar {
  position: sticky;
  top: var(--app-header-height, 64px);
  z-index: 10;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 16px;
  min-height: 72px;
  margin-bottom: 12px;
  padding: 8px 0;
  border-bottom: 1px solid var(--color-border);
  background: var(--color-surface);
}

.builder-action-bar__context {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 16px;
  min-width: 0;
}

.builder-action-bar__preset {
  min-width: 0;
  overflow: hidden;
  color: var(--color-muted);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.builder-action-bar__dirty {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 6px;
  // Semantic warning ink, not --color-warning: the raw warning tone fails
  // WCAG 1.4.3 at this text size on the bar surface in both themes.
  color: var(--semantic-warning-ink);
  font-size: var(--font-size-secondary);
  white-space: nowrap;
}

.builder-action-bar__dirty-dot {
  flex: 0 0 auto;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  // Decorative (aria-hidden), so the warning tone may stay.
  background: var(--color-warning);
}

.builder-action-bar__status {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  min-width: 0;
  min-height: 32px;
}

.builder-action-bar__status .version-hint {
  margin-left: 0;
}

.builder-action-bar__actions {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 8px;
  margin-left: auto;
}

// Label stays on the form item; contextual help sits beside the control so it
// never becomes part of the control's accessible name (the label element).
.builder-control-with-hint {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
}

.builder-control-with-hint :deep(.el-input),
.builder-control-with-hint :deep(.el-select) {
  flex: 1 1 auto;
  min-width: 0;
}

// Validation text participates in flow so a wrapped (ru) message pushes the
// next row down instead of overlapping it.
.custom-client :deep(.el-form-item__error) {
  position: static;
}

// Label-left / control-right setting rows; the fixed label column is gone.
.builder-setting-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-4);
  min-height: var(--control-size-default);
  margin-bottom: 16px;
}

.builder-setting-row__label {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  min-width: 0;
  color: var(--color-text);
  font-size: var(--font-size-body);
  line-height: var(--line-height-body);
}

.builder-section-title {
  margin: 0;
  color: var(--color-text);
  font-size: 15px;
  font-weight: 700;
}

.builder-section-heading {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}

// The one-way transfer sub-group is the only h3 level inside a tab.
.builder-subgroup-title {
  margin: 0 0 var(--space-1);
  color: var(--color-text);
  font-size: var(--font-size-body);
  font-weight: 600;
}

.builder-subgroup-hint {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.version-hint {
  margin-left: 12px;
  font-size: 12px;
  line-height: 1.4;
  vertical-align: middle;

  &--loading { color: var(--color-primary); }
  &--empty   { color: var(--color-text); }
  &--ready   { color: var(--color-muted); }
  &--error   { color: var(--color-danger); }
}

:deep(.build-status-tag) {
  font-weight: 600;

  &.el-tag--info {
    color: var(--color-text);
    background-color: var(--color-surface-2);
    border-color: var(--color-border);
  }

  &.el-tag--warning {
    color: var(--color-text);
    background-color: var(--color-warning-soft);
    border-color: var(--color-warning);
  }

  &.el-tag--success {
    color: var(--color-text);
    background-color: var(--color-success-soft);
    border-color: var(--color-success);
  }

  &.el-tag--danger {
    color: var(--color-text);
    background-color: var(--color-danger-soft);
    border-color: var(--color-danger);
  }
}

.preset-controls {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-width: 0;
}

.preset-select {
  flex: 1 1 auto;
  min-width: 0;
}

.preset-actions {
  display: flex;
  flex: 0 0 auto;
  flex-wrap: wrap;
  gap: 8px;
}

.preset-action-group {
  display: flex;
  align-items: center;
}

.preset-action-group--danger {
  margin-left: 4px;
  padding-left: 12px;
  border-left: 1px solid var(--color-border);
}

.preset-actions .el-button + .el-button {
  margin-left: 0;
}

.secret-toggle {
  display: inline-flex;
  align-items: center;
  min-height: 24px;
  padding: 0 8px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font: inherit;

  &:focus-visible {
    outline: 2px solid var(--el-color-primary);
    outline-offset: 2px;
  }
}

.clear-saved-password {
  margin-left: 0;
}

.endpoint-hint-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 2px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: help;
  font: inherit;

  &:focus-visible {
    outline: 2px solid var(--el-color-primary);
    outline-offset: 2px;
  }
}

.endpoint-hint-trigger--action {
  cursor: pointer;
  color: var(--el-color-primary);

  &:hover {
    color: var(--el-color-primary-light-3);
  }
}

// Permanent under-input fact line for the image fields; follows the muted
// secondary-text convention (.local-address-option__source). Deliberately not
// red: it is guidance, not a validation state — errors render in #error.
// Permanently visible mechanics note under the Branding section divider —
// shared across all three image fields; muted, never a validation state.
.branding-mechanics-note {
  margin: 0 0 8px;
  font-size: 12px;
  line-height: 1.5;
  color: var(--el-text-color-secondary);
}

// Single informational banner for a deployment without a public API server —
// warning, never an error state; the branding image fields stay usable.
.branding-public-origin-alert {
  margin-bottom: 12px;
}

.local-address-note {
  margin: 0 0 12px;
  color: var(--el-text-color-secondary);
  line-height: 1.5;
}

.local-address-status {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 32px;
  color: var(--el-text-color-secondary);
}

.local-address-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.local-address-option {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  width: 100%;
  padding: 8px 12px;
  border: 1px solid var(--el-border-color);
  border-radius: 6px;
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;

  &:hover {
    border-color: var(--el-color-primary);
    color: var(--el-color-primary);
  }

  &:focus-visible {
    outline: 2px solid var(--el-color-primary);
    outline-offset: 2px;
  }
}

.local-address-option__value {
  font-weight: 600;
  font-family: monospace;
}

.local-address-option__source {
  font-size: 12px;
  color: var(--el-text-color-secondary);
}

.build-history {
  position: relative;

  :deep(.el-pagination) {
    justify-content: flex-end;
  }
}

.build-status-trigger {
  display: inline-flex;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: transparent;
  cursor: pointer;
  font: inherit;

  &:focus-visible {
    outline: 2px solid var(--el-color-primary);
    outline-offset: 2px;
  }
}

:global(.build-log-popover) {
  max-width: calc(100vw - 24px);
}

.build-history-status {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}

@media (max-width: 900px) {
  .preset-controls {
    align-items: stretch;
    flex-direction: column;
  }

  .preset-select,
  .preset-actions {
    width: 100%;
  }

  .preset-actions .el-button {
    margin-left: 0;
  }

  .preset-action-group--danger {
    margin-top: 4px;
    margin-left: 0;
    padding-top: 8px;
    padding-left: 0;
    border-top: 1px solid var(--color-border);
    border-left: 0;
  }

  .build-history :deep(.el-pagination) {
    justify-content: flex-start;
    max-width: 100%;
    overflow-x: auto;
    flex-wrap: wrap;
    row-gap: 8px;
  }
}
</style>
