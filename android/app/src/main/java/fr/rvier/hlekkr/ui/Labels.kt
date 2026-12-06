package fr.rvier.hlekkr.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import fr.rvier.hlekkr.R

/**
 * The strings that name values of the API, each called prefix + value with
 * dashes as underscores ("problem_" + "mass-deletion" is
 * problem_mass_deletion). Listed rather than looked up by name, so that the
 * build sees them used; mobile/strings_test.go checks that every problem
 * kind of the core is here.
 */
private val labelIds = intArrayOf(
    R.string.folder_state_idle,
    R.string.folder_state_scanning,
    R.string.folder_state_syncing,
    R.string.folder_state_error,
    R.string.network_unmetered,
    R.string.network_metered,
    R.string.network_none,
    R.string.type_sendreceive,
    R.string.type_sendonly,
    R.string.type_receiveonly,
    R.string.type_vault,
    R.string.trust_trusted,
    R.string.trust_untrusted,
    R.string.problem_root_missing,
    R.string.problem_folder_error,
    R.string.problem_mass_deletion,
    R.string.problem_file_error,
    R.string.problem_conflict,
    R.string.problem_waiting_peer,
    R.string.problem_stale_device,
    R.string.problem_protocol_incompatible,
    R.string.problem_stalled,
    R.string.problem_untrusted_statement,
    R.string.problem_key_rotation_needed,
    R.string.problem_self_revoked,
    R.string.problem_hub_unreachable,
    R.string.problem_ddns_failed,
    R.string.problem_vault_tampered,
    R.string.problem_vault_block_corrupt,
    R.string.problem_vault_key_retired,
    R.string.problem_vault_unreadable,
    R.string.problem_no_recovery_sheet,
    R.string.problem_restore_pending,
    R.string.problem_mobile_data_cap,
    R.string.problem_problems_truncated,
)

/** The label of an API value (folder state, problem kind, trust…); the value itself when unknown. */
@Composable
fun label(prefix: String, value: String): String {
    val res = LocalResources.current
    val byName = remember(res) { labelIds.associateBy { res.getResourceEntryName(it) } }
    val id = byName[prefix + value.replace('-', '_')] ?: return value
    return stringResource(id)
}
