package fr.rvier.hlekkr.ui

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.os.Build
import android.os.Environment
import android.os.PowerManager
import android.provider.Settings
import android.view.WindowManager
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.core.app.NotificationManagerCompat
import androidx.core.net.toUri
import fr.rvier.hlekkr.Connected
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONObject
import java.io.File
import java.time.YearMonth
import java.time.format.DateTimeFormatter

/**
 * The permissions background sync needs, each with its state and the way to
 * grant it. [compact]: only the missing ones, nothing if none; otherwise one
 * line once all are granted. [only]: a subset ("files", "battery",
 * "notifications").
 */
@Composable
fun Permissions(compact: Boolean, only: Set<String>? = null) {
    val ctx = LocalContext.current
    // Re-read when the person comes back from the system settings.
    val files = polled(every = 1500) { Environment.isExternalStorageManager() }
    val battery = polled(every = 1500) {
        ctx.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(ctx.packageName)
    }
    val notifications = polled(every = 1500) { NotificationManagerCompat.from(ctx).areNotificationsEnabled() }
    val ask = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {}
    class Row(val key: String, val granted: Boolean?, val title: Int, val text: Int, val grant: () -> Unit)
    val rows = listOf(
        Row("files", files, R.string.all_files, R.string.all_files_text) {
            ctx.startActivity(Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, "package:${ctx.packageName}".toUri()))
        },
        Row("battery", battery, R.string.battery, R.string.battery_text) {
            @Suppress("BatteryLife")
            ctx.startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, "package:${ctx.packageName}".toUri()))
        },
        Row("notifications", notifications, R.string.notifications, R.string.notifications_text) {
            if (Build.VERSION.SDK_INT >= 33) ask.launch(Manifest.permission.POST_NOTIFICATIONS)
            else ctx.startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, ctx.packageName))
        },
    ).filter { only == null || it.key in only }
    val shown = if (compact) rows.filter { it.granted == false } else rows
    if (shown.isEmpty()) return
    if (!compact && only == null && rows.all { it.granted == true }) {
        Group(stringResource(R.string.permissions_title)) {
            Item(stringResource(R.string.permissions_all_ok), stringResource(R.string.permissions_all_ok_text),
                icon = { Badge(Glyphs.Check, Tone.GOOD) })
        }
        return
    }
    Group(stringResource(if (compact) R.string.setup_title else R.string.permissions_title)) {
        shown.forEach { r ->
            val ok = r.granted == true
            Item(
                stringResource(r.title),
                stringResource(if (ok) R.string.granted else r.text),
                icon = { Badge(if (ok) Glyphs.Check else Glyphs.Warning, if (ok) Tone.GOOD else Tone.ATTENTION) },
                trailing = if (ok) null else {
                    { TextButton(onClick = r.grant) { Text(stringResource(R.string.grant)) } }
                },
            )
        }
    }
}

/** This phone, background work, permissions, security and the app (D47). */
@Composable
fun SettingsScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val copied = stringResource(R.string.copied)
    val st = polled(every = 5000) { JSONObject(core.api("GET", "/status")) }
    Page(stringResource(R.string.tab_settings), onBack = nav::back, large = true) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (st != null) {
                item {
                    Group(stringResource(R.string.this_device)) {
                        val id = st.optString("deviceId")
                        Item(
                            st.optString("name"),
                            stringResource(R.string.device_id, id.split('-').take(2).joinToString("-") + "…"),
                            icon = { Tile(Glyphs.Devices, TileStyle.YELLOW) },
                            trailing = {
                                IconButton(onClick = {
                                    ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("", id))
                                    chrome.say(copied)
                                }) { Icon(Glyphs.Copy, stringResource(R.string.copy_id)) }
                            },
                        )
                    }
                }
            }
            item { StayConnected() }
            item { MobileData(core) }
            item { Permissions(compact = false) }
            item {
                Group(stringResource(R.string.security_title)) {
                    Item(stringResource(R.string.sheet_title), stringResource(R.string.sheet_short),
                        icon = { Tile(Glyphs.Sheet, TileStyle.ORANGE) }, onClick = { nav.open("sheet") })
                    Item(stringResource(R.string.restore_title), stringResource(R.string.restore_short),
                        icon = { Tile(Glyphs.Restore, TileStyle.AQUA) }, onClick = { nav.open("restore") })
                }
            }
            item {
                Group(stringResource(R.string.about_title)) {
                    Item(stringResource(R.string.version_title), st?.optString("version"), icon = { Tile(Glyphs.Info, TileStyle.NEUTRAL) })
                    Item(stringResource(R.string.intro_title), stringResource(R.string.intro_short),
                        icon = { Tile(Glyphs.Check, TileStyle.NEUTRAL) }, onClick = { nav.open("intro") })
                    Item(stringResource(R.string.licenses_title), stringResource(R.string.licenses_text),
                        icon = { Tile(Glyphs.Sheet, TileStyle.NEUTRAL) }, onClick = { nav.open("licenses") })
                }
            }
        }
    }
}

/** "Stay connected" (D46): off, on Wi-Fi, or always. */
@Composable
private fun StayConnected() {
    val ctx = LocalContext.current
    var mode by remember { mutableStateOf(Connected.mode(ctx)) }
    var open by remember { mutableStateOf(false) }
    val options = listOf(
        Connected.OFF to stringResource(R.string.connected_off),
        Connected.WIFI to stringResource(R.string.connected_wifi),
        Connected.ALWAYS to stringResource(R.string.connected_always),
    )
    Group(stringResource(R.string.background_title)) {
        Item(
            stringResource(R.string.connected_title),
            options.first { it.first == mode }.second,
            icon = { Tile(Glyphs.Sync, if (mode == Connected.OFF) TileStyle.NEUTRAL else TileStyle.AQUA) },
            onClick = { open = true },
        )
    }
    if (open) {
        AlertDialog(
            onDismissRequest = { open = false },
            title = { Text(stringResource(R.string.connected_title)) },
            text = {
                Column {
                    Text(stringResource(R.string.connected_text), style = MaterialTheme.typography.bodyMedium)
                    Spacer(Modifier.size(8.dp))
                    Choices(options, mode) { v ->
                        open = false
                        mode = v
                        Connected.set(ctx, v)
                    }
                }
            },
            confirmButton = { TextButton(onClick = { open = false }) { Text(stringResource(R.string.close)) } },
        )
    }
}

/** This month's mobile data and the monthly cap (SPEC.md §10). */
@Composable
private fun MobileData(core: Core) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    var tick by remember { mutableIntStateOf(0) }
    var open by remember { mutableStateOf(false) }
    val md = polled(tick, every = 5000) { JSONObject(core.api("GET", "/status")).optJSONObject("mobileData") } ?: return
    val month = runCatching {
        YearMonth.parse(md.optString("month")).format(DateTimeFormatter.ofPattern("MMMM yyyy", java.util.Locale.FRENCH))
    }.getOrDefault(md.optString("month"))
    val cap = md.optLong("cap")
    val capText = if (cap == 0L) stringResource(R.string.mobile_data_no_cap) else size(cap)
    Group(stringResource(R.string.mobile_data)) {
        Item(
            stringResource(R.string.mobile_data_used, size(md.optLong("used")), month),
            if (md.optBoolean("capReached")) stringResource(R.string.mobile_data_reached)
            else stringResource(R.string.mobile_data_cap_is, capText),
            supportingColor = if (md.optBoolean("capReached")) MaterialTheme.colorScheme.error
            else MaterialTheme.colorScheme.onSurfaceVariant,
            onClick = { open = true },
        )
    }
    if (open) {
        val options = (listOf(0L, 500 * MB, 1000 * MB, 2000 * MB, 5000 * MB, 10000 * MB) + cap).distinct()
            .sortedBy { if (it == 0L) -1 else it }
        AlertDialog(
            onDismissRequest = { open = false },
            title = { Text(stringResource(R.string.mobile_data_cap_title)) },
            text = {
                Column {
                    Text(stringResource(R.string.mobile_data_cap_text), style = MaterialTheme.typography.bodyMedium)
                    Spacer(Modifier.size(8.dp))
                    Choices(options.map { it to if (it == 0L) stringResource(R.string.mobile_data_no_cap) else size(it) }, cap) { v ->
                        open = false
                        scope.launch {
                            runCatching { core.api("POST", "/mobile-data", JSONObject().put("cap", v)) }
                                .onFailure { chrome.say(friendly(ctx, it)) }
                            tick++
                        }
                    }
                }
            },
            confirmButton = { TextButton(onClick = { open = false }) { Text(stringResource(R.string.close)) } },
        )
    }
}

/** The recovery sheet (SPEC.md §14), shown to be printed; no screenshot while it is shown. */
@Composable
fun RecoverySheetScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    var sheet by remember { mutableStateOf<JSONObject?>(null) }
    val activity = LocalActivity.current
    DisposableEffect(Unit) {
        activity?.window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        onDispose { activity?.window?.clearFlags(WindowManager.LayoutParams.FLAG_SECURE) }
    }
    Page(stringResource(R.string.sheet_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(stringResource(R.string.sheet_text), style = MaterialTheme.typography.bodyLarge)
            Group { Item(stringResource(R.string.sheet_warning_title), stringResource(R.string.sheet_warning),
                icon = { Badge(Glyphs.Lock, Tone.ATTENTION) }) }
            val s = sheet
            if (s == null) {
                Button(onClick = {
                    scope.launch {
                        runCatching { JSONObject(core.api("POST", "/recovery-sheet")) }
                            .onSuccess { sheet = it }.onFailure { chrome.say(friendly(ctx, it)) }
                    }
                }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.sheet_create)) }
            } else {
                s.optJSONObject("qr")?.optJSONArray("rows")?.let {
                    QrCode(it, stringResource(R.string.sheet_title), Modifier.fillMaxWidth())
                }
                SelectionContainer {
                    Text(groups(s.optString("text")), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodyMedium)
                }
                OutlinedButton(onClick = { sheet = null }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.sheet_hide)) }
            }
        }
    }
}

/** The sheet's text as printed by the CLI: groups of six characters. */
private fun groups(text: String): String {
    val prefix = text.substringBefore(':')
    val body = text.substringAfter(':')
    return "$prefix:\n" + body.chunked(6).chunked(4).joinToString("\n") { it.joinToString(" ") }
}

/** Restoration from a recovery sheet and an untrusted node. */
@Composable
fun RestoreScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var text by remember { mutableStateOf("") }
    var scanning by remember { mutableStateOf(false) }
    var dir by remember { mutableStateOf(File(Environment.getExternalStorageDirectory(), "Restauration").path) }
    var started by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    Page(stringResource(R.string.restore_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            if (started) {
                Group { Item(stringResource(R.string.restore_started_title), stringResource(R.string.restore_started),
                    icon = { Badge(Glyphs.Check, Tone.GOOD) }) }
                Button(onClick = { nav.home() }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                return@Column
            }
            Text(stringResource(R.string.restore_text), style = MaterialTheme.typography.bodyLarge)
            if (scanning) {
                WithCamera { QrScanner({ text = it; scanning = false }, Modifier.fillMaxWidth()) }
                TextButton(onClick = { scanning = false }) { Text(stringResource(R.string.cancel)) }
            } else {
                OutlinedButton(onClick = { scanning = true }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.restore_scan)) }
            }
            OutlinedTextField(text, { text = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.restore_sheet)) }, minLines = 3)
            OutlinedTextField(dir, { dir = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.restore_dir)) })
            Permissions(compact = true, only = setOf("files"))
            ErrorText(error)
            Button(enabled = text.isNotBlank(), modifier = Modifier.fillMaxWidth(), onClick = {
                scope.launch {
                    error = null
                    runCatching { core.api("POST", "/restore", JSONObject().put("sheet", text).put("dir", dir)) }
                        .onSuccess { started = true }.onFailure { error = friendly(ctx, it) }
                }
            }) { Text(stringResource(R.string.restore_start)) }
        }
    }
}
