package fr.rvier.hlekkr.ui

import android.Manifest
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.os.PowerManager
import android.provider.Settings
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONObject
import java.time.YearMonth
import java.time.format.DateTimeFormatter
import java.io.File

@Composable
fun SettingsScreen(core: Core, onLicenses: () -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var error by remember { mutableStateOf<String?>(null) }
    // Re-read when the user comes back from the system settings.
    val allFiles = polled(every = 1500) { Environment.isExternalStorageManager() }
    val battery = polled(every = 1500) {
        ctx.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(ctx.packageName)
    }
    val notify = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {}
    Column(
        Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text(stringResource(R.string.tab_settings), style = MaterialTheme.typography.headlineSmall)
        Section(stringResource(R.string.all_files)) {
            Text(stringResource(if (allFiles == true) R.string.granted else R.string.all_files_text), style = MaterialTheme.typography.bodySmall)
            if (allFiles == false) Button(onClick = {
                ctx.startActivity(Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:${ctx.packageName}")))
            }) { Text(stringResource(R.string.grant)) }
        }
        Section(stringResource(R.string.battery)) {
            Text(stringResource(if (battery == true) R.string.granted else R.string.battery_text), style = MaterialTheme.typography.bodySmall)
            if (battery == false) Button(onClick = {
                @Suppress("BatteryLife")
                ctx.startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:${ctx.packageName}")))
            }) { Text(stringResource(R.string.grant)) }
        }
        if (Build.VERSION.SDK_INT >= 33) {
            Section(stringResource(R.string.notifications)) {
                Text(stringResource(R.string.notifications_text), style = MaterialTheme.typography.bodySmall)
                OutlinedButton(onClick = { notify.launch(Manifest.permission.POST_NOTIFICATIONS) }) { Text(stringResource(R.string.grant)) }
            }
        }
        MobileData(core) { error = it }
        RecoverySheet(core) { error = it }
        Restore(core) { error = it }
        Section(stringResource(R.string.licenses_title), onClick = onLicenses) {
            Text(stringResource(R.string.licenses_text), style = MaterialTheme.typography.bodySmall)
        }
        ErrorText(error)
    }
}

/** This month's mobile data and the monthly cap (SPEC.md §10). */
@Composable
private fun MobileData(core: Core, onError: (String?) -> Unit) {
    val scope = rememberCoroutineScope()
    var tick by remember { mutableIntStateOf(0) }
    val md = polled(tick, every = 5000) { JSONObject(core.api("GET", "/status")).optJSONObject("mobileData") } ?: return
    Section(stringResource(R.string.mobile_data)) {
        val month = runCatching {
            YearMonth.parse(md.optString("month")).format(DateTimeFormatter.ofPattern("MMMM yyyy"))
        }.getOrDefault(md.optString("month"))
        Text(stringResource(R.string.mobile_data_used, size(md.optLong("used")), month))
        if (md.optBoolean("capReached")) Text(stringResource(R.string.mobile_data_reached), color = MaterialTheme.colorScheme.error)
        Text(stringResource(R.string.mobile_data_cap_title), style = MaterialTheme.typography.labelMedium)
        Text(stringResource(R.string.mobile_data_cap_text), style = MaterialTheme.typography.bodySmall)
        val cap = md.optLong("cap")
        val options = (listOf(0L, 500 * MB, 1000 * MB, 2000 * MB, 5000 * MB, 10000 * MB) + cap).distinct().sortedBy { if (it == 0L) -1 else it }
        Choices(options.map { it to if (it == 0L) stringResource(R.string.mobile_data_no_cap) else size(it) }, cap) { v ->
            scope.launch {
                runCatching { core.api("POST", "/mobile-data", JSONObject().put("cap", v)) }
                    .onSuccess { onError(null) }.onFailure { onError(it.message) }
                tick++
            }
        }
    }
}

/** The recovery sheet (SPEC.md §14), shown to be printed. */
@Composable
private fun RecoverySheet(core: Core, onError: (String?) -> Unit) {
    val scope = rememberCoroutineScope()
    var sheet by remember { mutableStateOf<JSONObject?>(null) }
    Section(stringResource(R.string.sheet_title)) {
        Text(stringResource(R.string.sheet_text), style = MaterialTheme.typography.bodySmall)
        Button(onClick = {
            scope.launch {
                runCatching { JSONObject(core.api("POST", "/recovery-sheet")) }
                    .onSuccess { sheet = it; onError(null) }.onFailure { onError(it.message) }
            }
        }) { Text(stringResource(R.string.sheet_create)) }
        sheet?.let { s ->
            Text(stringResource(R.string.sheet_warning), color = MaterialTheme.colorScheme.error)
            s.optJSONObject("qr")?.optJSONArray("rows")?.let { QrCode(it, Modifier.fillMaxWidth()) }
            SelectionContainer {
                Text(groups(s.optString("text")), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
            }
            OutlinedButton(onClick = { sheet = null }) { Text(stringResource(R.string.sheet_hide)) }
        }
    }
}

/** The sheet's text as printed by the CLI: groups of six characters. */
private fun groups(text: String): String {
    val prefix = text.substringBefore(':')
    val body = text.substringAfter(':')
    return "$prefix:\n" + body.chunked(6).chunked(8).joinToString("\n") { it.joinToString(" ") }
}

/** Restoration from a recovery sheet and an untrusted node. */
@Composable
private fun Restore(core: Core, onError: (String?) -> Unit) {
    val scope = rememberCoroutineScope()
    var text by remember { mutableStateOf("") }
    var dir by remember { mutableStateOf(File(Environment.getExternalStorageDirectory(), "Restauration").path) }
    var started by remember { mutableStateOf(false) }
    Section(stringResource(R.string.restore_title)) {
        Text(stringResource(R.string.restore_text), style = MaterialTheme.typography.bodySmall)
        ScanButton { text = it }
        OutlinedTextField(text, { text = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.restore_sheet)) }, minLines = 3)
        OutlinedTextField(dir, { dir = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.restore_dir)) })
        Button(enabled = text.isNotBlank(), onClick = {
            scope.launch {
                runCatching { core.api("POST", "/restore", JSONObject().put("sheet", text).put("dir", dir)) }
                    .onSuccess { started = true; onError(null) }.onFailure { onError(it.message) }
            }
        }) { Text(stringResource(R.string.restore_start)) }
        if (started) Text(stringResource(R.string.restore_started), color = MaterialTheme.colorScheme.primary)
    }
}
