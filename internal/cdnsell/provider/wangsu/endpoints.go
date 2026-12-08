package wangsu

import (
	"net/url"
	"strconv"
)

// CDN Pro 接口路径常量（docId 26159/26306/26308/26310/26324/27034/27038/26412 等，
// 2026-12-08 真机全部实测通过）。网宿专属路径只允许出现在本包内（任务书 4 节）。
const (
	pathProperties     = "/cdn/properties"
	pathDeploymentTask = "/cdn/deploymentTasks"
	pathValidations    = "/cdn/validations"
	pathHostnames      = "/cdn/hostnames"
	pathEdgeHostnames  = "/cdn/edgeHostnames"
	pathCertificates   = "/cdn/certificates"
	pathPurges         = "/cdn/purges"
	pathPrefetches     = "/cdn/prefetches"
	pathReportVol      = "/cdn/report/vol"
)

func propertyPath(propertyID string) string {
	return pathProperties + "/" + url.PathEscape(propertyID)
}

func propertyVersionsPath(propertyID string) string {
	return propertyPath(propertyID) + "/versions"
}

func propertyVersionPath(propertyID string, version int) string {
	return propertyVersionsPath(propertyID) + "/" + strconv.Itoa(version)
}

func deploymentTaskPath(taskID string) string {
	return pathDeploymentTask + "/" + url.PathEscape(taskID)
}

func validationPath(taskID string) string {
	return pathValidations + "/" + url.PathEscape(taskID)
}

func hostnamePath(hostname string) string {
	return pathHostnames + "/" + url.PathEscape(hostname)
}
