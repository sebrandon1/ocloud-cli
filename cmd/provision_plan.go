package cmd

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newProvisionPlanCommand(opts *options) *cobra.Command {
	var (
		file            string
		id              string
		statePath       string
		templateVersion string
		nodeGroup       string
		hwProfile       string
		exitCode        bool
	)
	cmd := &cobra.Command{
		Use:   "plan [-f FILE] [--id UUID]",
		Short: "Preview a create, update, upgrade or hardware-profile change",
		Long: `Render the desired ProvisioningRequest, read the live one, and print the
create/change/remove plan without writing anything. The operation is inferred
from the flags:

  -f values.yaml                         create (or compare an existing request)
  --id UUID -f params.yaml               update templateParameters
  --id UUID --template-version VERSION   upgrade
  --id UUID --node-group G --hwprofile P hardware-profile change

--exit-code returns 0 when there is no diff, 2 when the plan contains changes,
and 1 when the plan cannot be produced. Without --exit-code a successful plan
returns 0 whether or not it contains changes.`,
		Example: `  ocloud provision plan -f examples/provision-values.yaml
  ocloud provision plan --id <uuid> -f params.yaml --exit-code
  ocloud provision plan --id <uuid> --template-version v4-22-2
  ocloud provision plan --id <uuid> --node-group controller --hwprofile example-sno -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			operation, err := planOperation(file, id, templateVersion, nodeGroup, hwProfile)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			var plan *ocloud.Plan
			switch operation {
			case "create":
				values, err := ocloud.LoadProvisionValues(file)
				if err != nil {
					return err
				}
				if statePath == "" {
					statePath = filepath.Join(filepath.Dir(file), ".ocloud", "state.yaml")
				}
				state, err := loadProvisionState(statePath)
				if err != nil {
					return err
				}
				_, _, plan, err = ocloud.PlanCreateProvision(ctx, clients.Dyn, values, state.Requests[values.Name])
				if err != nil {
					return err
				}
			case "update":
				params, err := loadTemplateParameters(file)
				if err != nil {
					return err
				}
				plan, err = ocloud.PlanUpdateProvision(ctx, clients.Dyn, id, params)
				if err != nil {
					return printPlanBeforeError(cmd, plan, err)
				}
			case "upgrade":
				plan, err = ocloud.PlanUpgradeProvision(ctx, clients.Dyn,
					hubProfile(ctx, cmd, clients.Dyn), id, templateVersion)
				if err != nil {
					return printPlanBeforeError(cmd, plan, err)
				}
			case "hwprofile-change":
				plan, err = ocloud.PlanChangeHardwareProfile(ctx, clients.Dyn, id, nodeGroup, hwProfile)
				if err != nil {
					return printPlanBeforeError(cmd, plan, err)
				}
			}
			if err := printPlan(cmd, plan); err != nil {
				return err
			}
			if exitCode && plan.HasChanges() {
				// The plan is the output; Cobra must not add an error line or
				// usage text before main exits with the documented status.
				cmd.Root().SilenceErrors = true
				return &exitError{code: 2, err: errPlanChanges}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "values file (create) or templateParameters file (update)")
	cmd.Flags().StringVar(&id, "id", "", "ProvisioningRequest UUID for an update, upgrade or hardware-profile plan")
	cmd.Flags().StringVar(&statePath, "state", "", "where create remembers request UUIDs (default .ocloud/state.yaml next to the values file)")
	cmd.Flags().StringVar(&templateVersion, "template-version", "", "ClusterTemplate version for an upgrade plan")
	cmd.Flags().StringVar(&nodeGroup, "node-group", "", "node group for a hardware-profile plan")
	cmd.Flags().StringVar(&hwProfile, "hwprofile", "", "HardwareProfile for a hardware-profile plan")
	cmd.Flags().BoolVar(&exitCode, "exit-code", false, "exit 2 when the plan contains changes")
	return cmd
}

func planOperation(file, id, templateVersion, nodeGroup, hwProfile string) (string, error) {
	switch {
	case templateVersion != "":
		if id == "" {
			return "", fmt.Errorf("--template-version requires --id")
		}
		if file != "" || nodeGroup != "" || hwProfile != "" {
			return "", fmt.Errorf("an upgrade plan takes only --id and --template-version")
		}
		return "upgrade", nil
	case nodeGroup != "" || hwProfile != "":
		if id == "" {
			return "", fmt.Errorf("--node-group and --hwprofile require --id")
		}
		if nodeGroup == "" || hwProfile == "" {
			return "", fmt.Errorf("a hardware-profile plan requires both --node-group and --hwprofile")
		}
		if file != "" {
			return "", fmt.Errorf("a hardware-profile plan takes no values file")
		}
		return "hwprofile-change", nil
	case id != "":
		if file == "" {
			return "", fmt.Errorf("an update plan requires -f with templateParameters")
		}
		return "update", nil
	default:
		if file == "" {
			return "", fmt.Errorf("a create plan requires -f; use --id for a day-2 plan")
		}
		return "create", nil
	}
}

// printPlan writes the structured document or the human plan. Warnings stay in
// the structured document rather than being mixed into stdout.
func printPlan(cmd *cobra.Command, plan *ocloud.Plan) error {
	if done, err := printStructured(cmd, plan); done {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "plan: %s ProvisioningRequest %s\n", plan.Operation, plan.ProvisioningRequest)
	if !plan.HasChanges() {
		_, err := fmt.Fprintln(out, "No changes.")
		return err
	}
	for _, entry := range plan.Entries {
		if entry.Action == ocloud.PlanNoop {
			continue
		}
		line := ""
		if entry.Path == "" {
			switch entry.Action {
			case ocloud.PlanCreate:
				line = "+ create " + entry.Object
			case ocloud.PlanRemove:
				line = "- remove " + entry.Object
			}
		} else {
			switch entry.Action {
			case ocloud.PlanCreate:
				line = fmt.Sprintf("+ set %s: %s", entry.Path, fmt.Sprint(entry.After))
			case ocloud.PlanRemove:
				line = fmt.Sprintf("- remove %s (was %s)", entry.Path, fmt.Sprint(entry.Before))
			case ocloud.PlanChange:
				line = fmt.Sprintf("~ change %s: %s -> %s", entry.Path, fmt.Sprint(entry.Before), fmt.Sprint(entry.After))
			}
		}
		if entry.Reason != "" {
			line += " (" + entry.Reason + ")"
		}
		if plan.UpgradeMechanism != "" && entry.Path == "spec.templateVersion" {
			line += " (upgrade mechanism: " + plan.UpgradeMechanism + ")"
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	for _, warning := range plan.Warnings {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
	}
	return nil
}

func printPlanBeforeError(cmd *cobra.Command, plan *ocloud.Plan, err error) error {
	if plan != nil {
		_ = printPlan(cmd, plan)
	}
	return err
}
