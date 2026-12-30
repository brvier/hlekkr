package fr.rvier.hlekkr.ui

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.os.Build
import android.os.Environment
import android.os.PowerManager
import android.provider.Settings
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.IntentCompat
import androidx.core.net.toUri
import fr.rvier.hlekkr.Connected
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONObject
import java.time.YearMonth
import java.time.format.DateTimeFormatter

/**
 * The permissions background sync needs, each with its state and the way to
 * grant it. [compact]: only the missing ones, nothing if none; otherwise one
 * line once all are granted. [only]: a subset ("files", "battery", "unused",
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
    // Android stops an app that is not opened for a few months: its wakes
    // are erased, and nothing is synchronized until it is opened again.
    val unused = polled(every = 1500) { ctx.packageManager.isAutoRevokeWhitelisted }
    val notificationSettings = Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, ctx.packageName)
    val ask = rememberAsk(Manifest.permission.POST_NOTIFICATIONS, notificationSettings)
    class Row(val key: String, val granted: Boolean?, val title: Int, val text: Int, val grant: () -> Unit)
    val rows = listOf(
        Row("files", files, R.string.all_files, R.string.all_files_text) {
            ctx.openFirst(
                Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, "package:${ctx.packageName}".toUri()),
                Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION),
            )
        },
        Row("battery", battery, R.string.battery, R.string.battery_text) {
            @Suppress("BatteryLife")
            ctx.openFirst(
                Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, "package:${ctx.packageName}".toUri()),
                Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS),
            )
        },
        Row("unused", unused, R.string.unused, R.string.unused_text) {
            ctx.openFirst(IntentCompat.createManageUnusedAppRestrictionsIntent(ctx, ctx.packageName))
        },
        Row("notifications", notifications, R.string.notifications, R.string.notifications_text) {
            if (Build.VERSION.SDK_INT >= 33) ask(true) else ctx.openFirst(notificationSettings)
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
            // Their keys keep their choices open when this phone comes above them.
            item(key = "connected") { StayConnected() }
            item(key = "mobile-data") { MobileData(core) }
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
    var open by rememberSaveable { mutableStateOf(false) }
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
        PickDialog(stringResource(R.string.connected_title), onDismiss = { open = false }) {
            Text(stringResource(R.string.connected_text), style = MaterialTheme.typography.bodyMedium)
            Spacer(Modifier.size(8.dp))
            Choices(options, mode) { v ->
                open = false
                mode = v
                Connected.set(ctx, v)
            }
        }
    }
}

/** This month's mobile data and the monthly cap (SPEC.md §10). */
@Composable
private fun MobileData(core: Core) {
    val chrome = LocalChrome.current
    var open by rememberSaveable { mutableStateOf(false) }
    val md = polled(chrome.acted, every = 5000) { JSONObject(core.api("GET", "/status")).optJSONObject("mobileData") } ?: return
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
        PickDialog(stringResource(R.string.mobile_data_cap_title), onDismiss = { open = false }) {
            Text(stringResource(R.string.mobile_data_cap_text), style = MaterialTheme.typography.bodyMedium)
            Spacer(Modifier.size(8.dp))
            Choices(options.map { it to if (it == 0L) stringResource(R.string.mobile_data_no_cap) else size(it) }, cap) { v ->
                open = false
                chrome.act { core.api("POST", "/mobile-data", JSONObject().put("cap", v)) }
            }
        }
    }
}
