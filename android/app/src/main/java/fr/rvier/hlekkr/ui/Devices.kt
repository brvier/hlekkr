package fr.rvier.hlekkr.ui

import android.content.ClipData
import android.content.ClipboardManager
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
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
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

@Composable
fun DevicesScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val me = polled(every = 10_000) { JSONObject(core.api("GET", "/status")) }
    val copied = stringResource(R.string.copied)
    Page(
        stringResource(R.string.tab_devices),
        fab = {
            ExtendedFloatingActionButton(
                onClick = { nav.open("add-device") },
                // The extended button hides its text from accessibility: the icon names it.
                icon = { Icon(Glyphs.Add, stringResource(R.string.add_device)) },
                text = { Text(stringResource(R.string.add_device)) },
            )
        },
    ) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (me != null) {
                item {
                    Group(stringResource(R.string.this_device)) {
                        val id = me.optString("deviceId")
                        Item(
                            me.optString("name"),
                            stringResource(R.string.device_id, id.split('-').take(2).joinToString("-") + "…"),
                            icon = { Badge(Glyphs.Devices, Tone.GOOD) },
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
            if (devices == null) return@LazyColumn
            item {
                Group(stringResource(R.string.group_title)) {
                    if (devices.isEmpty()) Note(stringResource(R.string.group_empty))
                    devices.forEach { d -> DeviceItem(d, onClick = { nav.open("device/" + d.optString("id")) }) }
                }
            }
        }
    }
}

/** A device of the group: its name, trust, and when it was last connected. */
@Composable
fun DeviceItem(d: JSONObject, onClick: (() -> Unit)? = null, trailing: (@Composable () -> Unit)? = null) {
    val connected = d.optBoolean("connected")
    val untrusted = d.optString("trust") == "untrusted"
    val kind = listOfNotNull(
        stringResource(if (untrusted) R.string.trust_untrusted_short else R.string.trust_trusted_short),
        if (d.optBoolean("hub")) stringResource(R.string.hub) else null,
    ).joinToString(" · ")
    val seen = if (connected) stringResource(R.string.connected_now)
    else ago(d.optString("lastSeen"))?.let { stringResource(R.string.last_seen, it) } ?: stringResource(R.string.never_seen)
    val problem = d.optString("problem")
    Item(
        deviceName(d),
        listOf(kind, seen, problem).filter { it.isNotEmpty() }.joinToString("\n"),
        icon = { Badge(if (untrusted) Glyphs.Lock else Glyphs.Devices, if (connected) Tone.GOOD else Tone.IDLE) },
        supportingColor = if (problem.isNotEmpty()) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
        onClick = onClick,
        trailing = trailing,
    )
}

/**
 * One device of the group (D43): its identifier and addresses, the folders
 * this phone shares with it, to share another or stop sharing one, and its
 * removal from the group.
 */
@Composable
fun DeviceScreen(core: Core, id: String, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    // Bumped after an action, to read the lists again at once.
    var tick by remember(id) { mutableIntStateOf(0) }
    var removing by remember(id) { mutableStateOf(false) }
    var sharing by remember(id) { mutableStateOf(false) }
    var unsharing by remember(id) { mutableStateOf<JSONObject?>(null) }
    val devices = polled(id, tick) { JSONArray(core.api("GET", "/devices")).objects() }
    val folders = polled(id, tick) { JSONArray(core.api("GET", "/folders")).objects() }
    val d = devices?.firstOrNull { it.optString("id") == id }
    val who = deviceName(d, id)
    fun act(done: String, block: suspend () -> Unit) {
        scope.launch {
            runCatching { block() }
                .onSuccess { chrome.say(done) }
                .onFailure { chrome.say(friendly(ctx, it)) }
            tick++
        }
    }
    val copied = stringResource(R.string.copied)
    val shared = folders.orEmpty().filter { id in it.optJSONArray("devices").strings() }
    val others = folders.orEmpty().filter { id !in it.optJSONArray("devices").strings() && it.optString("type") != "vault" }
    Page(who, onBack = nav::back) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (devices == null || folders == null) return@LazyColumn
            if (d == null) {
                item { Group { Note(stringResource(R.string.device_gone)) } }
                return@LazyColumn
            }
            item {
                Group {
                    DeviceItem(d)
                    Item(
                        stringResource(R.string.device_id_title),
                        id,
                        trailing = {
                            IconButton(onClick = {
                                ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("", id))
                                chrome.say(copied)
                            }) { Icon(Glyphs.Copy, stringResource(R.string.copy_id)) }
                        },
                    )
                }
            }
            val addresses = d.optJSONArray("addresses").strings()
            if (addresses.isNotEmpty()) {
                item { Group(stringResource(R.string.device_addresses)) { addresses.forEach { Item(it) } } }
            }
            item {
                Group(stringResource(R.string.device_folders)) {
                    if (shared.isEmpty()) Note(stringResource(R.string.device_folders_none))
                    shared.forEach { f ->
                        val tone = folderTone(f)
                        Item(
                            folderTitle(f),
                            folderState(f),
                            icon = { Badge(Glyphs.Folder, tone) },
                            onClick = { nav.open("folder/" + f.optString("id")) },
                            trailing = {
                                IconButton(onClick = { unsharing = f }) { Icon(Glyphs.Close, stringResource(R.string.unshare)) }
                            },
                        )
                    }
                    if (others.isNotEmpty()) {
                        Item(stringResource(R.string.share_folder), icon = { Badge(Glyphs.Add, Tone.IDLE) }, onClick = { sharing = true })
                    }
                }
            }
            item {
                Group {
                    Note(stringResource(R.string.device_remove_note))
                    Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
                        TextButton(
                            onClick = { removing = true },
                            colors = ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.error),
                        ) { Text(stringResource(R.string.device_remove)) }
                    }
                }
            }
        }
    }
    unsharing?.let { f ->
        val title = folderTitle(f)
        val done = stringResource(R.string.unshared_done, title, who)
        ConfirmDialog(
            stringResource(R.string.unshare_title, title, who),
            stringResource(R.string.unshare_text, who),
            stringResource(R.string.unshare_confirm),
            onConfirm = {
                act(done) {
                    core.api("DELETE", "/folders/" + f.optString("id") + "/devices/" + id)
                }
            },
            onDismiss = { unsharing = null },
        )
    }
    if (sharing) {
        PickDialog(stringResource(R.string.share_pick_device_title, who), onDismiss = { sharing = false }) {
            others.forEach { f ->
                val done = stringResource(R.string.shared_done, folderTitle(f), who)
                Item(folderTitle(f), prettyPath(f.optString("path")), icon = { Badge(Glyphs.Folder, Tone.IDLE) }, onClick = {
                    sharing = false
                    act(done) {
                        core.api("POST", "/folders/" + f.optString("id") + "/devices", JSONObject().put("device", id))
                    }
                })
            }
        }
    }
    if (removing) {
        val done = stringResource(R.string.device_removed, who)
        ConfirmDialog(
            stringResource(R.string.device_remove_title, who),
            stringResource(R.string.device_remove_text),
            stringResource(R.string.device_remove_confirm),
            onConfirm = {
                scope.launch {
                    runCatching { core.api("DELETE", "/devices/$id") }
                        .onSuccess { chrome.say(done); nav.back() }
                        .onFailure { chrome.say(friendly(ctx, it)) }
                }
            },
            onDismiss = { removing = false },
        )
    }
}
