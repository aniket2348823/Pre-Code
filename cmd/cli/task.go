package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// ─── vigil task ──────────────────────────────────────────────────────────

func taskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Manage agent tasks (create, list, get, cancel)",
	}
	cmd.AddCommand(taskCreateCmd(), taskListCmd(), taskGetCmd(), taskCancelCmd())
	return cmd
}

// ─── vigil task create ───────────────────────────────────────────────────

func taskCreateCmd() *cobra.Command {
	var projectID string
	cmd := &cobra.Command{
		Use:   "create [prompt]",
		Short: "Create a new agent task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				fmt.Fprintln(os.Stderr, "error: --token or VIGIL_API_TOKEN required")
				os.Exit(1)
			}
			if projectID == "" {
				fmt.Fprintln(os.Stderr, "error: --project required")
				os.Exit(1)
			}

			body := map[string]interface{}{
				"prompt":     args[0],
				"project_id": projectID,
			}
			b, _ := json.Marshal(body)

			url := baseURL + "/api/v1/tasks"
			req, err := http.NewRequest("POST", url, bytes.NewReader(b))
			if err != nil {
				return fmt.Errorf("create request: %w", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("api call failed: %w", err)
			}
			defer resp.Body.Close()

			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return fmt.Errorf("api error (%d): %s", resp.StatusCode, string(respBody))
			}

			var task map[string]interface{}
			if err := json.Unmarshal(respBody, &task); err != nil {
				return fmt.Errorf("parse response: %w", err)
			}

			fmt.Printf("Task created: %s\n", task["id"])
			fmt.Printf("  Status:  %s\n", task["status"])
			fmt.Printf("  Prompt:  %s\n", task["prompt"])
			fmt.Printf("  Project: %s\n", task["project_id"])
			return nil
		},
	}
	cmd.Flags().StringVar(&projectID, "project", "", "project ID (required)")
	return cmd
}

// ─── vigil task list ─────────────────────────────────────────────────────

func taskListCmd() *cobra.Command {
	var projectID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tasks in a project",
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				fmt.Fprintln(os.Stderr, "error: --token or VIGIL_API_TOKEN required")
				os.Exit(1)
			}
			if projectID == "" {
				fmt.Fprintln(os.Stderr, "error: --project required")
				os.Exit(1)
			}

			url := fmt.Sprintf("%s/api/v1/tasks?project_id=%s", baseURL, projectID)
			req, err := http.NewRequest("GET", url, nil)
			if err != nil {
				return fmt.Errorf("create request: %w", err)
			}
			req.Header.Set("Authorization", "Bearer "+token)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("api call failed: %w", err)
			}
			defer resp.Body.Close()

			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return fmt.Errorf("api error (%d): %s", resp.StatusCode, string(respBody))
			}

			// Response is {"data": [...], "meta": {...}}
			var envelope struct {
				Data []struct {
					ID      string `json:"id"`
					Status  string `json:"status"`
					Prompt  string `json:"prompt"`
					UserID  string `json:"user_id"`
					Created string `json:"created_at"`
				} `json:"data"`
			}
			if err := json.Unmarshal(respBody, &envelope); err != nil {
				return fmt.Errorf("parse response: %w", err)
			}

			if len(envelope.Data) == 0 {
				fmt.Println("No tasks found.")
				return nil
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tSTATUS\tPROMPT\tCREATED")
			for _, t := range envelope.Data {
				prompt := t.Prompt
				if len(prompt) > 60 {
					prompt = prompt[:57] + "..."
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.ID, t.Status, prompt, t.Created)
			}
			w.Flush()
			return nil
		},
	}
	cmd.Flags().StringVar(&projectID, "project", "", "project ID (required)")
	return cmd
}

// ─── vigil task get ──────────────────────────────────────────────────────

func taskGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get [taskID]",
		Short: "Get task details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				fmt.Fprintln(os.Stderr, "error: --token or VIGIL_API_TOKEN required")
				os.Exit(1)
			}

			url := fmt.Sprintf("%s/api/v1/tasks/%s", baseURL, args[0])
			req, err := http.NewRequest("GET", url, nil)
			if err != nil {
				return fmt.Errorf("create request: %w", err)
			}
			req.Header.Set("Authorization", "Bearer "+token)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("api call failed: %w", err)
			}
			defer resp.Body.Close()

			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return fmt.Errorf("api error (%d): %s", resp.StatusCode, string(respBody))
			}

			var task map[string]interface{}
			if err := json.Unmarshal(respBody, &task); err != nil {
				return fmt.Errorf("parse response: %w", err)
			}

			fmt.Printf("Task: %s\n", task["id"])
			fmt.Printf("  Status:    %s\n", task["status"])
			fmt.Printf("  Prompt:    %s\n", task["prompt"])
			fmt.Printf("  Project:   %s\n", task["project_id"])
			fmt.Printf("  User:      %s\n", task["user_id"])
			fmt.Printf("  Created:   %s\n", task["created_at"])
			if v, ok := task["result"]; ok && v != nil {
				fmt.Printf("  Result:    %s\n", v)
			}
			return nil
		},
	}
	return cmd
}

// ─── vigil task cancel ───────────────────────────────────────────────────

func taskCancelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cancel [taskID]",
		Short: "Cancel a running task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				fmt.Fprintln(os.Stderr, "error: --token or VIGIL_API_TOKEN required")
				os.Exit(1)
			}

			url := fmt.Sprintf("%s/api/v1/tasks/%s/cancel", baseURL, args[0])
			req, err := http.NewRequest("POST", url, nil)
			if err != nil {
				return fmt.Errorf("create request: %w", err)
			}
			req.Header.Set("Authorization", "Bearer "+token)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("api call failed: %w", err)
			}
			defer resp.Body.Close()

			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 400 {
				return fmt.Errorf("api error (%d): %s", resp.StatusCode, string(respBody))
			}

			fmt.Printf("Task %s cancelled.\n", args[0])
			return nil
		},
	}
	return cmd
}
