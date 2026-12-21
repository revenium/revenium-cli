package alerts

import (
	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
	"github.com/revenium/revenium-cli/internal/dryrun"
)

func newCreateCmd() *cobra.Command {
	var (
		name           string
		alertType      string
		metricType     string
		operatorType   string
		threshold      float64
		periodDuration string
		notifications  []string
		scope          cmd.AnomalyScope
	)

	c := &cobra.Command{
		Use:         "create",
		Short:       "Create an anomaly detection rule that generates AI alerts",
		Annotations: map[string]string{"mutating": "true"},
		Example: `  # Create a cost threshold alert
  revenium alerts create --name "High Cost Alert" --threshold 100

  # Create a tokens-per-minute alert
  revenium alerts create --name "TPM Spike" --metric-type TOKENS_PER_MINUTE --threshold 5000 --period ONE_HOUR

  # Scope a rule to one job type and two models
  revenium alerts create --name "claim-review cost" --threshold 100 --filter TASK_TYPE:IS:claim-review --filter MODEL:IN:gpt-4o,gpt-4.1`,
		RunE: func(c *cobra.Command, args []string) error {
			filters, err := cmd.ResolveAnomalyScope(c, scope)
			if err != nil {
				return err
			}

			body := map[string]interface{}{
				"name":                  name,
				"alertType":             alertType,
				"metricType":            metricType,
				"operatorType":          operatorType,
				"threshold":             threshold,
				"periodDuration":        periodDuration,
				"notificationAddresses": notifications,
				"slackConfigurations":   []interface{}{},
				"webhookConfigurations": []interface{}{},
				"enabled":               true,
				"firing":                false,
			}
			cmd.ApplyAnomalyScope(c, body, scope, filters)
			cmd.WarnUnscopedQualityRate(c.ErrOrStderr(), metricType, filters)
			cmd.NoteQualityRateThresholdPercent(c.ErrOrStderr(), metricType, threshold)

			if cmd.DryRun() {
				return dryrun.Render(cmd.Output, "create", "alert", "/v2/api/sources/ai/anomaly", body)
			}

			var result map[string]interface{}
			if err := cmd.APIClient.DoCreate(c.Context(), "/v2/api/sources/ai/anomaly", body, &result); err != nil {
				return err
			}
			return renderAlert(result)
		},
	}

	c.Flags().StringVar(&name, "name", "", "Alert rule name")
	c.Flags().StringVar(&alertType, "alert-type", "THRESHOLD", "Alert type (THRESHOLD, RELATIVE_CHANGE, CUMULATIVE_USAGE)")
	c.Flags().StringVar(&metricType, "metric-type", "TOTAL_COST", "Metric type (TOTAL_COST, TOKEN_COUNT, TOKENS_PER_MINUTE, etc.)")
	c.Flags().StringVar(&operatorType, "operator-type", "GREATER_THAN", "Operator (GREATER_THAN, LESS_THAN, etc.)")
	c.Flags().Float64Var(&threshold, "threshold", 0, "Threshold value; a QUALITY_RATE threshold is a percent (95 = 95%)")
	c.Flags().StringVar(&periodDuration, "period", "DAILY", "Evaluation period (DAILY, WEEKLY, MONTHLY, QUARTERLY)")
	c.Flags().StringSliceVar(&notifications, "notify", []string{}, "Notification email addresses")
	cmd.AddAnomalyScopeFlags(c, &scope)
	_ = c.MarkFlagRequired("name")
	_ = c.MarkFlagRequired("threshold")

	return c
}
